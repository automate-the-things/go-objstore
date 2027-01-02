// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package local

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	oldContent = "old content"
	newContent = "the new content"
)

var errBroken = errors.New("disk is gone")

// completeUpload stores content under a key with a multipart upload of one part.
func completeUpload(t *testing.T, store *Local, key, content string) error {
	t.Helper()
	id, part := startUpload(t, store, key, content)
	return store.CompleteMultipartUpload(t.Context(), key, id, []common.CompletedPart{part})
}

func startUpload(t *testing.T, store *Local, key, content string) (string, common.CompletedPart) {
	t.Helper()
	id, err := store.InitiateMultipartUpload(t.Context(), key, nil)
	require.NoError(t, err)
	part, err := store.UploadPart(t.Context(), key, id, 1, strings.NewReader(content), int64(len(content)))
	require.NoError(t, err)
	return id, common.CompletedPart{PartNumber: 1, ETag: part.ETag}
}

// eachWrite runs a test for a put and for a multipart completion.
func eachWrite(t *testing.T, test func(t *testing.T, write func(store *Local, key, content string) error)) {
	t.Helper()
	t.Run("put", func(t *testing.T) {
		test(t, func(store *Local, key, content string) error {
			return store.Put(key, strings.NewReader(content))
		})
	})
	t.Run("multipart completion", func(t *testing.T) {
		test(t, func(store *Local, key, content string) error {
			t.Helper()
			return completeUpload(t, store, key, content)
		})
	})
}

// newRecordedStore returns a store with a change log.
func newRecordedStore(t *testing.T) (*Local, *mockChangeLog) {
	t.Helper()
	store, changes := newFoldingStore(t, nil)
	store.names = nil
	return store, changes
}

func requireContent(t *testing.T, store *Local, key, want string) {
	t.Helper()
	body, err := store.Get(key)
	require.NoError(t, err)
	defer func() { _ = body.Close() }()
	got, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, want, string(got))
}

func recordedChanges(changes *mockChangeLog) []string {
	var recorded []string
	for _, event := range changes.getEvents() {
		recorded = append(recorded, event.Operation+" "+event.Key)
	}
	return recorded
}

// setFlushObject replaces the flush of the directory of an object during a test.
func setFlushObject(t *testing.T, flush func(root *os.Root, dir string) error) {
	t.Helper()
	original := flushObject
	t.Cleanup(func() { flushObject = original })
	flushObject = flush
}

// A write whose listed name cannot be found is refused before readers see it.
func TestWriteWithoutListedNameKeepsObject(t *testing.T) {
	eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
		store, changes := newFoldingStore(t, errUnreadable)
		target := filepath.Join(store.path, "REPORTS", "a")
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
		require.NoError(t, os.WriteFile(target, []byte(oldContent), 0o600))

		require.ErrorIs(t, write(store, "REPORTS/a", newContent), errUnreadable)
		requireContent(t, store, "REPORTS/a", oldContent)
		assert.Empty(t, changes.getEvents())
	})
}

// A lookup that fails only after the new object is in place does not lose the change.
func TestWriteIsRecordedWhenLaterLookupFails(t *testing.T) {
	eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
		store, changes := newFoldingStore(t, nil)
		require.NoError(t, store.Put("REPORTS/a", strings.NewReader(oldContent)))
		store.names = func(root *os.Root) fs.FS {
			disk := foldingDisk{FS: root.FS()}
			if body, err := root.ReadFile("REPORTS/a"); err != nil || string(body) == newContent {
				disk.readErr = errUnreadable
			}
			return disk
		}

		require.NoError(t, write(store, "REPORTS/a", newContent))
		requireContent(t, store, "REPORTS/a", newContent)
		assert.Equal(t, []string{"put reports/a", "put reports/a"}, recordedChanges(changes))
	})
}

// A write that fails after its commit point returns the error, and the change is
// recorded, because readers see the new object.
func TestWriteThatFailsAfterCommitIsRecorded(t *testing.T) {
	const key = "reports/a"
	eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
		t.Run("rename of the metadata", func(t *testing.T) {
			store, changes := newRecordedStore(t)
			// A file cannot replace a directory.
			blocked := filepath.Join(store.path, "reports", "a"+metadataSuffix)
			require.NoError(t, os.MkdirAll(blocked, 0o750))

			require.Error(t, write(store, key, newContent))
			stored, err := os.ReadFile(filepath.Join(store.path, "reports", "a"))
			require.NoError(t, err)
			assert.Equal(t, newContent, string(stored))
			assert.Equal(t, []string{"put " + key}, recordedChanges(changes))
		})
		t.Run("last flush of the directory", func(t *testing.T) {
			store, changes := newRecordedStore(t)
			setFlushObject(t, func(root *os.Root, dir string) error {
				if _, err := root.Lstat(rootName(key) + metadataSuffix); err == nil {
					return errBroken
				}
				return syncDir(root, dir)
			})

			require.ErrorIs(t, write(store, key, newContent), errBroken)
			requireContent(t, store, key, newContent)
			assert.Equal(t, []string{"put " + key}, recordedChanges(changes))
		})
	})
}

// A change that the change log refuses is not reported as a success.
func TestChangeThatIsNotRecordedIsAnError(t *testing.T) {
	const key = "reports/a"
	eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
		store, changes := newRecordedStore(t)
		changes.err = errBroken
		require.ErrorIs(t, write(store, key, newContent), errBroken)
		requireContent(t, store, key, newContent)
	})
	t.Run("delete", func(t *testing.T) {
		store, changes := newRecordedStore(t)
		require.NoError(t, store.Put(key, strings.NewReader(oldContent)))
		changes.err = errBroken
		require.ErrorIs(t, store.Delete(key), errBroken)
	})
}

// A delete flushes the directory when the body is gone and the metadata still there,
// so a power loss never brings back a body without its at-rest key ID.
func TestDeleteFlushesDirectory(t *testing.T) {
	const key = "reports/a"
	store, _ := newRecordedStore(t)
	require.NoError(t, store.Put(key, strings.NewReader(oldContent)))
	flushes := 0
	setFlushObject(t, func(root *os.Root, dir string) error {
		flushes++
		assert.NoFileExists(t, filepath.Join(store.path, "reports", "a"))
		assert.FileExists(t, filepath.Join(store.path, "reports", "a"+metadataSuffix))
		return syncDir(root, dir)
	})

	require.NoError(t, store.Delete(key))
	assert.Equal(t, 1, flushes)
	assert.NoDirExists(t, filepath.Join(store.path, "reports"))
}

// A delete whose flush fails returns the error and is recorded, because readers no
// longer see the object. The next delete flushes again before it finds no object.
func TestDeleteWhoseFlushFailsIsRecorded(t *testing.T) {
	const key = "reports/a"
	store, changes := newRecordedStore(t)
	require.NoError(t, store.Put(key, strings.NewReader(oldContent)))
	flushErr := errBroken
	setFlushObject(t, func(*os.Root, string) error { return flushErr })

	require.ErrorIs(t, store.Delete(key), errBroken)
	exists, err := store.Exists(t.Context(), key)
	require.NoError(t, err)
	assert.False(t, exists)
	want := []string{"put " + key, "delete " + key}
	assert.Equal(t, want, recordedChanges(changes))

	require.ErrorIs(t, store.Delete(key), errBroken)
	flushErr = nil
	require.ErrorIs(t, store.Delete(key), common.ErrKeyNotFound)
	assert.Equal(t, want, recordedChanges(changes))
}

// A completion whose change was not recorded can run again and then records it.
func TestCompletionRunsAgainUntilRecorded(t *testing.T) {
	const key = "reports/a"
	store, changes := newRecordedStore(t)
	id, part := startUpload(t, store, key, newContent)
	parts := []common.CompletedPart{part}

	changes.err = errBroken
	require.ErrorIs(t, store.CompleteMultipartUpload(t.Context(), key, id, parts), errBroken)
	changes.err = nil
	require.NoError(t, store.CompleteMultipartUpload(t.Context(), key, id, parts))
	requireContent(t, store, key, newContent)
	assert.Equal(t, []string{"put " + key}, recordedChanges(changes))
}
