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
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/internal/filelock"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// contextChanges returns each kind of change of the shared object with a context.
func contextChanges(t *testing.T, store *Local) map[string]func(context.Context) error {
	t.Helper()
	uploadID, err := store.InitiateMultipartUpload(t.Context(), sharedKey, nil)
	require.NoError(t, err)
	part, err := store.UploadPart(t.Context(), sharedKey, uploadID, 1, strings.NewReader("other"), int64(len("other")))
	require.NoError(t, err)
	return map[string]func(context.Context) error{
		"put": func(ctx context.Context) error {
			return store.PutWithContext(ctx, sharedKey, strings.NewReader("other"))
		},
		"update": func(ctx context.Context) error { return store.UpdateMetadata(ctx, sharedKey, &common.Metadata{}) },
		"complete": func(ctx context.Context) error {
			return store.CompleteMultipartUpload(ctx, sharedKey, uploadID, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}})
		},
		"delete": func(ctx context.Context) error { return store.DeleteWithContext(ctx, sharedKey) },
	}
}

// requireUnchanged checks that the object is the one of the parent, with its metadata,
// and that nothing else is in its directory but the names of keep.
func requireUnchanged(t *testing.T, store *Local, keep ...string) {
	t.Helper()
	writer, err := readShared(store)
	require.NoError(t, err)
	require.Equal(t, "parent", writer)
	metadata, err := store.GetMetadata(t.Context(), sharedKey)
	require.NoError(t, err)
	require.Equal(t, "parent", metadata.Custom["writer"])
	entries, err := os.ReadDir(filepath.Join(store.path, "dir"))
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	require.ElementsMatch(t, append(keep, "shared", "shared"+metadataSuffix), names)
}

// putParent stores the shared object of these tests.
func putParent(t *testing.T, store *Local) {
	t.Helper()
	metadata := &common.Metadata{Custom: map[string]string{"writer": "parent"}}
	require.NoError(t, store.PutWithMetadata(t.Context(), sharedKey, strings.NewReader("parent"), metadata))
}

// A change that waits for another one ends with its context, whichever of the locks it
// waits for. It changes nothing, and it leaves no turn and no lock file.
func TestWaitForObjectEndsWithContext(t *testing.T) {
	lock := lockName("shared")
	for name, test := range map[string]struct {
		hold func(t *testing.T, store *Local) (release func())
		keep []string // what the holder has in the directory
	}{
		"turn": {hold: func(t *testing.T, store *Local) func() {
			dir, err := openObjectDir(openTestRoot(t, store.path), sharedKey)
			require.NoError(t, err)
			t.Cleanup(func() { _ = dir.Close() })
			release, err := takeTurn(t.Context(), dir, "shared")
			require.NoError(t, err)
			return release
		}},
		"lock file": {keep: []string{lock}, hold: func(t *testing.T, store *Local) func() {
			root := openTestRoot(t, filepath.Join(store.path, "dir"))
			release, err := holdLockFile(t.Context(), root, lock)
			require.NoError(t, err)
			return release
		}},
		"directory": {hold: func(t *testing.T, store *Local) func() {
			release, err := filelock.HoldDir(openTestRoot(t, store.path), "dir")
			require.NoError(t, err)
			return release
		}},
	} {
		t.Run(name, func(t *testing.T) {
			store := sharedStore(t, t.TempDir(), "parent")
			putParent(t, store)
			changes := contextChanges(t, store)
			release := test.hold(t, store)
			for operation, change := range changes {
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				require.ErrorIs(t, requireEnds(t, func() error { return change(ctx) }), context.DeadlineExceeded, operation)
				cancel()
				requireUnchanged(t, store, test.keep...)
			}
			release()
			requireNoTurns(t)
			require.NoError(t, changes["complete"](t.Context()))
			require.NoError(t, changes["delete"](t.Context()))
		})
	}
}

// A context that ends when the wait is over still stops the change.
func TestContextEndsAfterWait(t *testing.T) {
	store := sharedStore(t, t.TempDir(), "parent")
	putParent(t, store)
	changes := contextChanges(t, store)
	original := lockObjectFile
	t.Cleanup(func() { lockObjectFile = original })
	for operation, change := range changes {
		ctx, cancel := context.WithCancel(t.Context())
		lockObjectFile = func(file *os.File, wait bool) error {
			defer cancel()
			return original(file, wait)
		}
		require.ErrorIs(t, change(ctx), context.Canceled, operation)
		requireUnchanged(t, store)
	}
	requireNoTurns(t)
}
