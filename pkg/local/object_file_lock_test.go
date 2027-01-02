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
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	otherWriterDir  = "OBJSTORE_TEST_OTHER_WRITER_DIR"
	otherWriterPuts = "OBJSTORE_TEST_OTHER_WRITER_PUTS"
	sharedKey       = "dir/shared"
)

// sharedStore returns a store on dir whose writes use the first of the keys.
func sharedStore(t *testing.T, dir string, keyIDs ...string) *Local {
	t.Helper()
	store := New().(*Local)
	require.NoError(t, store.Configure(map[string]string{"path": dir}, noCreds))
	t.Cleanup(store.Close)
	store.SetAtRestEncrypterFactory(keyedFactory(keyIDs...))
	return store
}

// putAndRead stores bodies of the writer under the shared key. After each one it
// reads a whole body of one of the two writers and changes the metadata.
func putAndRead(store *Local, writer string, puts int) error {
	for i := range puts {
		body := writer + strings.Repeat(".", i)
		if err := store.Put(sharedKey, strings.NewReader(body)); err != nil {
			return fmt.Errorf("put %d of %s: %w", i, writer, err)
		}
		if _, err := readShared(store); err != nil {
			return fmt.Errorf("read %d of %s: %w", i, writer, err)
		}
		update := &common.Metadata{Custom: map[string]string{"writer": writer}}
		if err := store.UpdateMetadata(context.Background(), sharedKey, update); err != nil {
			return fmt.Errorf("update %d of %s: %w", i, writer, err)
		}
	}
	return nil
}

// readShared returns the writer of the stored body.
func readShared(store *Local) (string, error) {
	r, err := store.Get(sharedKey)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(r)
	return strings.TrimRight(string(data), "."), err
}

// TestOtherWriterProcess is the second process of the tests below.
func TestOtherWriterProcess(t *testing.T) {
	dir := os.Getenv(otherWriterDir)
	if dir == "" {
		t.Skip("runs only as the second process of another test")
	}
	var puts int
	_, err := fmt.Sscan(os.Getenv(otherWriterPuts), &puts)
	require.NoError(t, err)
	require.NoError(t, putAndRead(sharedStore(t, dir, "child", "parent"), "child", puts))
}

// startOtherWriter starts the second process. The channel gets its error at its end.
func startOtherWriter(t *testing.T, dir string, puts int) <-chan error {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^TestOtherWriterProcess$") // #nosec G204 -- this test binary
	child.Env = append(os.Environ(), otherWriterDir+"="+dir, fmt.Sprintf("%s=%d", otherWriterPuts, puts))
	var output strings.Builder
	child.Stdout, child.Stderr = &output, &output
	require.NoError(t, child.Start())
	done := make(chan error, 1)
	go func() {
		err := child.Wait()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, output.String())
		}
		done <- err
	}()
	return done
}

// A process that has its new body and metadata under the waiting names keeps
// another process from settling them. Both writes succeed, one after the other.
func TestOverwriteWaitsForOtherProcess(t *testing.T) {
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent", "child")
	require.NoError(t, store.Put(sharedKey, strings.NewReader("first")))

	var done <-chan error
	early := false
	flush := flushObject
	t.Cleanup(func() { flushObject = flush })
	flushObject = func(root *os.Root, name string) error {
		if done == nil { // the waiting files are there, and the body is not committed
			done = startOtherWriter(t, dir, 1)
			select {
			case err := <-done:
				early = true
				assert.NoError(t, err)
			case <-time.After(time.Second):
			}
		}
		return flush(root, name)
	}
	err := store.Put(sharedKey, strings.NewReader("parent"))
	require.NoError(t, err)
	require.False(t, early, "the other process wrote the object during the overwrite")
	require.NoError(t, <-done)
	writer, err := readShared(store)
	require.NoError(t, err)
	assert.Equal(t, "child", writer)
}

// Two processes overwrite, read and update one object with keys of their own. No
// call fails, and the object is readable all the time.
func TestTwoProcessesShareObject(t *testing.T) {
	const puts = 12
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent", "child")
	done := startOtherWriter(t, dir, puts)
	assert.NoError(t, putAndRead(store, "parent", puts))
	require.NoError(t, <-done)
	_, err := readShared(store)
	require.NoError(t, err)
	entries, err := os.ReadDir(filepath.Join(dir, "dir"))
	require.NoError(t, err)
	require.Len(t, entries, 2, "only the body and its metadata stay")
}

// A store whose file system has no locks refuses a change, unless the settings say
// that no other process uses it.
func TestChangeNeedsFileLock(t *testing.T) {
	lock := lockObjectFile
	t.Cleanup(func() { lockObjectFile = lock })
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent")
	require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))

	lockObjectFile = func(*os.File, bool) error { return errors.ErrUnsupported }
	for name, change := range map[string]func(*Local) error{
		"put":    func(l *Local) error { return l.Put(sharedKey, strings.NewReader("other")) },
		"update": func(l *Local) error { return l.UpdateMetadata(t.Context(), sharedKey, nil) },
		"delete": func(l *Local) error { return l.Delete(sharedKey) },
	} {
		err := change(store)
		require.ErrorIs(t, err, errors.ErrUnsupported, name)
		require.ErrorContains(t, err, settingSingleProcess, name)
	}
	writer, err := readShared(store)
	require.NoError(t, err)
	require.Equal(t, "parent", writer)

	single := New().(*Local)
	require.NoError(t, single.Configure(map[string]string{"path": dir, settingSingleProcess: "true"}, noCreds))
	t.Cleanup(single.Close)
	require.NoError(t, single.Put(sharedKey, strings.NewReader("single")))
	require.NoError(t, single.Delete(sharedKey))
}

// A lock file that cannot be opened stops an overwrite and a delete. One that a stopped
// process left behind stops neither.
func TestLockFileOfObject(t *testing.T) {
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent")
	lock := filepath.Join(dir, "dir", lockName("shared"))
	require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))

	require.NoError(t, os.WriteFile(lock, nil, 0600))
	require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
	_, err := os.Stat(lock)
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, os.Mkdir(lock, 0700))
	require.ErrorIs(t, store.Put(sharedKey, strings.NewReader("other")), errNoLockFile)
	writer, err := readShared(store)
	require.NoError(t, err)
	require.Equal(t, "parent", writer)
	require.ErrorIs(t, store.Delete(sharedKey), errNoLockFile)
	_, err = readShared(store)
	require.NoError(t, err)

	require.NoError(t, os.Remove(lock))
	require.NoError(t, store.Delete(sharedKey))
	_, err = store.Get(sharedKey)
	require.ErrorIs(t, err, common.ErrKeyNotFound)
}
