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

//go:build unix

package local

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// setOpenLockFile replaces the opening of the lock files with an error during a test.
func setOpenLockFile(t *testing.T, err error) {
	t.Helper()
	original := openLockFile
	t.Cleanup(func() { openLockFile = original })
	openLockFile = func(_ *os.Root, name string) (*os.File, error) {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: err}
	}
}

// A lock file that cannot be opened can be held by another process. The object then
// stays as it is, and the delete returns the error.
func TestDeleteNeedsLockFile(t *testing.T) {
	for _, reason := range []error{syscall.EACCES, syscall.EMFILE, syscall.EIO} {
		t.Run(reason.Error(), func(t *testing.T) {
			dir := t.TempDir()
			store := sharedStore(t, dir, "parent")
			changes := newMockChangeLog()
			require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
			store.SetChangeLog(changes)

			setOpenLockFile(t, reason)
			err := store.Delete(sharedKey)
			require.ErrorIs(t, err, errNoLockFile)
			require.ErrorIs(t, err, reason)
			require.Empty(t, changes.getEvents())
			writer, err := readShared(store)
			require.NoError(t, err)
			require.Equal(t, "parent", writer)

			// One process alone needs no lock file.
			single := New().(*Local)
			require.NoError(t, single.Configure(map[string]string{"path": dir, settingSingleProcess: "true"}, noCreds))
			t.Cleanup(single.Close)
			require.NoError(t, single.Delete(sharedKey))
		})
	}
}

// A disk without room for the lock file stops a put and not a delete, unless a lock
// file is there.
func TestDeleteOnFullDisk(t *testing.T) {
	for _, full := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		t.Run(full.Error(), func(t *testing.T) {
			dir := t.TempDir()
			store := sharedStore(t, dir, "parent")
			require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
			lock := filepath.Join(dir, "dir", lockName("shared"))
			require.NoError(t, os.WriteFile(lock, nil, 0600))

			setOpenLockFile(t, full)
			require.ErrorIs(t, store.Put(sharedKey, strings.NewReader("other")), full)
			require.ErrorIs(t, store.Delete(sharedKey), full)
			writer, err := readShared(store)
			require.NoError(t, err)
			require.Equal(t, "parent", writer)

			require.NoError(t, os.Remove(lock))
			require.NoError(t, store.Delete(sharedKey))
			_, err = store.Get(sharedKey)
			require.ErrorIs(t, err, common.ErrKeyNotFound)
		})
	}
}
