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
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// The lock file of a change under way is not an object: no listing shows it, and its
// name is not a key. The directory of a first write is not a common prefix yet.
func TestLockFileIsNotListed(t *testing.T) {
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent")
	require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "new"), 0700))
	for _, name := range []string{"dir", "new"} {
		root, err := os.OpenRoot(filepath.Join(dir, name))
		require.NoError(t, err)
		t.Cleanup(func() { _ = root.Close() })
		release, err := holdLockFile(t.Context(), root, lockName("shared"))
		require.NoError(t, err)
		t.Cleanup(release)
		require.FileExists(t, filepath.Join(dir, name, lockName("shared")))
	}

	for _, prefix := range []string{"", "dir/", "dir/."} {
		keys, err := store.List(prefix)
		require.NoError(t, err)
		if prefix == "dir/." {
			require.Empty(t, keys)
		} else {
			require.Equal(t, []string{sharedKey}, keys, "prefix %q", prefix)
		}
	}
	for _, name := range []string{"dir/", "new/"} {
		lockKey := name + lockName("shared")
		keys, err := store.List(lockKey)
		if err == nil { // a refused prefix is fine too
			require.Empty(t, keys)
		}
		require.Error(t, store.Put(lockKey, strings.NewReader("x")))
		_, err = store.Get(lockKey)
		require.Error(t, err)
		require.Error(t, store.Delete(lockKey))
		require.FileExists(t, filepath.Join(dir, filepath.FromSlash(lockKey)))
	}

	page, err := store.ListWithOptions(t.Context(), &common.ListOptions{Delimiter: "/"})
	require.NoError(t, err)
	require.Empty(t, page.Objects)
	require.Equal(t, []string{"dir/"}, page.CommonPrefixes)
	page, err = store.ListWithOptions(t.Context(), &common.ListOptions{Prefix: "dir/", Delimiter: "/"})
	require.NoError(t, err)
	require.Len(t, page.Objects, 1)
	require.Equal(t, sharedKey, page.Objects[0].Key)
}

// The holder removes the lock file while another call waits for it. The waiting call
// gets the lock of a file without a name, sees that a third call holds the new file,
// and waits for that one.
func TestWaiterOfRemovedLockFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file can keep its name on Windows")
	}
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	const name = "lock"
	background := context.Background() // its waits do not ask again and again
	releaseFirst, err := holdLockFile(background, root, name)
	require.NoError(t, err)

	lock := lockObjectFile
	t.Cleanup(func() { lockObjectFile = lock })
	var calls atomic.Int32
	waiting, again := make(chan struct{}), make(chan struct{})
	third := make(chan func(), 1)
	lockObjectFile = func(file *os.File, wait bool) error {
		switch calls.Add(1) {
		case 1: // the waiting call
			close(waiting)
			if err := lock(file, wait); err != nil {
				return err
			}
			release, err := holdLockFile(background, root, name)
			third <- release
			return err
		case 3: // the waiting call with the new file
			close(again)
		}
		return lock(file, wait)
	}

	type held struct {
		release func()
		err     error
	}
	second := make(chan held, 1)
	go func() {
		release, err := holdLockFile(background, root, name)
		second <- held{release, err}
	}()
	<-waiting
	releaseFirst()
	releaseThird := <-third
	require.NotNil(t, releaseThird)
	select {
	case <-again:
	case <-second:
		t.Fatal("two calls hold the lock at the same time")
	}
	select {
	case <-second:
		t.Fatal("two calls hold the lock at the same time")
	case <-time.After(100 * time.Millisecond):
	}
	releaseThird()
	got := <-second
	require.NoError(t, got.err)
	_, err = root.Stat(name)
	require.NoError(t, err, "the holder has the file under its name")
	got.release()
	_, err = root.Stat(name)
	require.ErrorIs(t, err, os.ErrNotExist)
}
