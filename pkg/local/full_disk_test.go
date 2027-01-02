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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/internal/filelock"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	fullDiskDir     = "OBJSTORE_TEST_FULL_DISK_DIR"
	fullDiskStarted = "started"
)

// fileChanges appends each operation and its key to a file that processes share. It
// calls during before the first record.
type fileChanges struct {
	name   string
	during func()
}

func (c *fileChanges) RecordChange(event ChangeEvent) error {
	if during := c.during; during != nil {
		c.during = nil
		during()
	}
	file, err := os.OpenFile(c.name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	_, err = fmt.Fprintln(file, event.Operation, event.Key)
	return err
}

// noRoomFor makes the disk full for the new lock file of one object during a test.
func noRoomFor(t *testing.T, base string) {
	t.Helper()
	original := openLockFile
	t.Cleanup(func() { openLockFile = original })
	openLockFile = func(dir *os.Root, name string) (*os.File, error) {
		if _, err := dir.Lstat(name); err != nil && name == lockName(base) {
			return nil, &fs.PathError{Op: "openat", Path: name, Err: syscall.ENOSPC}
		}
		return original(dir, name)
	}
}

// TestFullDiskOtherProcess is the second process of TestDeleteOnFullDiskIsRecordedFirst.
func TestFullDiskOtherProcess(t *testing.T) {
	dir := os.Getenv(fullDiskDir)
	if dir == "" {
		t.Skip("runs only as the second process of another test")
	}
	store := sharedStore(t, filepath.Join(dir, "store"), "parent")
	store.SetChangeLog(&fileChanges{name: filepath.Join(dir, "changes")})
	require.NoError(t, os.WriteFile(filepath.Join(dir, fullDiskStarted), nil, 0600))
	store.pruneEmptyDirs(filepath.Dir(sharedKey))
	require.NoError(t, store.Put(sharedKey, strings.NewReader("child")))
}

// A delete has no room for its lock file. Another process has room and puts the object
// again before the delete is recorded: it waits, so the change log has the delete first.
// It also leaves the empty directory, which has the lock. Another caller can
// change other objects of the directory during the delete.
func TestDeleteOnFullDiskIsRecordedFirst(t *testing.T) {
	for name, hasSidecar := range map[string]bool{"with sidecar": true, "without sidecar": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			store := sharedStore(t, filepath.Join(dir, "store"), "parent")
			require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
			if !hasSidecar {
				require.NoError(t, os.Remove(filepath.Join(store.path, sharedKey+metadataSuffix)))
			}
			noRoomFor(t, "shared")

			var output strings.Builder
			child := exec.Command(os.Args[0], "-test.run=^TestFullDiskOtherProcess$") // #nosec G204 -- this test binary
			child.Env = append(os.Environ(), fullDiskDir+"="+dir)
			child.Stdout, child.Stderr = &output, &output
			done := make(chan error, 1)
			early := false
			changes := &fileChanges{name: filepath.Join(dir, "changes")}
			changes.during = func() {
				if hasSidecar { // the other object would keep the directory
					other := sharedStore(t, store.path, "parent")
					meanwhile(func() { assert.NoError(t, other.Put("dir/other", strings.NewReader("other"))) })
				}
				if !assert.NoError(t, child.Start()) {
					return
				}
				go func() { done <- child.Wait() }()
				assert.Eventually(t, func() bool {
					_, err := os.Stat(filepath.Join(dir, fullDiskStarted))
					return err == nil
				}, 20*time.Second, 5*time.Millisecond)
				select {
				case err := <-done:
					early = true
					done <- err
				case <-time.After(orderedWait):
				}
			}
			store.SetChangeLog(changes)
			require.NoError(t, store.Delete(sharedKey))
			require.NoError(t, <-done, "%s", &output)
			require.False(t, early, "the other process put the object before the delete was recorded")

			recorded, err := os.ReadFile(changes.name)
			require.NoError(t, err)
			require.Equal(t, "delete "+sharedKey+"\nput "+sharedKey+"\n", string(recorded))
			writer, err := readShared(store)
			require.NoError(t, err)
			require.Equal(t, "child", writer)
			require.Empty(t, heldDirectories.of)
		})
	}
}

// A delete on a full disk waits for the directory while another process holds it. When
// that one has removed the directory, there is no object.
func TestDeleteOnFullDiskWaitsForDirectory(t *testing.T) {
	store := sharedStore(t, t.TempDir(), "parent")
	require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
	noRoomFor(t, "shared")
	root := openTestRoot(t, store.path)
	release, err := filelock.HoldDir(root, "dir")
	require.NoError(t, err)

	deleted := make(chan error, 1)
	go func() { deleted <- store.Delete(sharedKey) }()
	select {
	case err := <-deleted:
		t.Fatalf("the delete did not wait: %v", err)
	case <-time.After(orderedWait / 5):
	}
	require.NoError(t, root.RemoveAll("dir"))
	release()
	require.ErrorIs(t, <-deleted, common.ErrKeyNotFound)
}

// Deletes of two objects in one directory can overlap on a full disk, also when one runs
// while the other is recorded.
func TestDeletesShareHeldDirectory(t *testing.T) {
	store, other, changes := newOrderedPair(t)
	require.NoError(t, store.Put("dir/a", strings.NewReader(oldContent)))
	require.NoError(t, store.Put("dir/b", strings.NewReader(oldContent)))
	setOpenLockFile(t, syscall.ENOSPC)
	changes.interrupt(opDelete, func() { meanwhile(func() { assert.NoError(t, other.Delete("dir/b")) }) })
	require.NoError(t, store.Delete("dir/a"))
	require.Equal(t, []string{opPut, opDelete}, changes.recorded("dir/a"))
	require.Equal(t, []string{opPut, opDelete}, changes.recorded("dir/b"))
	require.NoDirExists(t, filepath.Join(store.path, "dir"))
	require.Empty(t, heldDirectories.of)
}

// A delete whose key names an empty directory leaves it while another delete has it, and
// records nothing. The next one removes it.
func TestDeleteOfHeldDirectory(t *testing.T) {
	store, changes := newRecordedStore(t)
	require.NoError(t, os.Mkdir(filepath.Join(store.path, "dir"), 0o750))
	release, err := filelock.HoldDir(openTestRoot(t, store.path), "dir")
	require.NoError(t, err)

	require.ErrorIs(t, store.Delete("dir"), filelock.ErrLocked)
	require.DirExists(t, filepath.Join(store.path, "dir"))
	require.Empty(t, recordedChanges(changes))

	release()
	require.NoError(t, store.Delete("dir"))
	require.NoDirExists(t, filepath.Join(store.path, "dir"))
	require.Equal(t, []string{"delete dir"}, recordedChanges(changes))
}

// A delete on a full disk has removed the last file of its directory and is not in the
// change log yet. A delete of the directory itself leaves it until then.
func TestDeleteOnFullDiskKeepsItsDirectory(t *testing.T) {
	store, other, changes := newOrderedPair(t)
	require.NoError(t, store.Put("dir/a", strings.NewReader(oldContent)))
	require.NoError(t, os.Remove(filepath.Join(store.path, "dir", "a"+metadataSuffix)))
	setOpenLockFile(t, syscall.ENOSPC)
	changes.interrupt(opDelete, func() {
		// A full disk has no room for the file with which the delete keeps the directory.
		entries, err := os.ReadDir(filepath.Join(store.path, "dir"))
		assert.NoError(t, err)
		for _, entry := range entries {
			assert.NoError(t, os.Remove(filepath.Join(store.path, "dir", entry.Name())))
		}
		meanwhile(func() { assert.ErrorIs(t, other.Delete("dir"), filelock.ErrLocked) })
		assert.DirExists(t, filepath.Join(store.path, "dir"))
	})
	require.NoError(t, store.Delete("dir/a"))
	require.Equal(t, []string{opPut, opDelete}, changes.recorded("dir/a"))
	require.Empty(t, changes.recorded("dir"))
}

// A bucket stays while a delete in it is not in the change log yet.
func TestDeleteBucketWithHeldDirectory(t *testing.T) {
	for _, held := range []string{"bkt", "bkt/dir"} {
		t.Run(held, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "bkt", "dir"), 0700))
			buckets, err := NewBuckets(map[string]string{settingBucketRoot: dir})
			require.NoError(t, err)
			release, err := filelock.HoldDir(openTestRoot(t, dir), held)
			require.NoError(t, err)
			require.ErrorIs(t, buckets.DeleteBucket(t.Context(), "bkt"), common.ErrBucketNotEmpty)
			require.DirExists(t, filepath.Join(dir, held))
			release()
			require.NoError(t, buckets.DeleteBucket(t.Context(), "bkt"))
		})
	}
}

// setHoldDir makes the hold of each directory end with an error during a test.
func setHoldDir(t *testing.T, err error) {
	t.Helper()
	original := holdDir
	t.Cleanup(func() { holdDir = original })
	holdDir = func(*os.Root, string) (func(), error) { return nil, err }
}

// A directory stays when it cannot be asked whether somebody holds it. The delete of its
// last object is complete all the same. Where directories have no hold, nobody has it.
func TestEmptyDirectoryNeedsKnownHold(t *testing.T) {
	for name, test := range map[string]struct {
		err   error
		stays bool
	}{
		"input or output error": {syscall.EIO, true},
		"no permission":         {fs.ErrPermission, true},
		"no locks left":         {syscall.ENOLCK, true},
		"no hold here":          {errors.ErrUnsupported, false},
	} {
		t.Run(name, func(t *testing.T) {
			store := sharedStore(t, t.TempDir(), "parent")
			require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
			setHoldDir(t, test.err)
			require.NoError(t, store.Delete(sharedKey))
			exists, err := store.Exists(t.Context(), sharedKey)
			require.NoError(t, err)
			require.False(t, exists)

			dir := filepath.Join(store.path, "dir")
			if !test.stays {
				require.NoDirExists(t, dir)
				return
			}
			require.DirExists(t, dir)
			require.ErrorIs(t, removeEmptyDir(openTestRoot(t, store.path), "dir"), test.err)
			require.DirExists(t, dir)
		})
	}
}

// A bucket stays when its directories cannot be asked whether somebody holds them, and
// the error says why.
func TestDeleteBucketNeedsKnownHold(t *testing.T) {
	for _, dirs := range []string{"bkt", "bkt/dir"} {
		t.Run(dirs, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, dirs), 0700))
			buckets, err := NewBuckets(map[string]string{settingBucketRoot: dir})
			require.NoError(t, err)
			setHoldDir(t, syscall.EIO)
			require.ErrorIs(t, buckets.DeleteBucket(t.Context(), "bkt"), syscall.EIO)
			require.DirExists(t, filepath.Join(dir, dirs))
		})
	}
}
