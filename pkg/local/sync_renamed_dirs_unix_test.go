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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// leaveDirs makes dir below base as a process does that stops before it has
// flushed the parent of any directory it made.
func leaveDirs(t *testing.T, base, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(base, dir), 0750); err != nil {
		t.Fatal(err)
	}
}

// durableTempDir returns a new directory to which every entry is flushed. r
// forgets those flushes.
func durableTempDir(t *testing.T, r *dirFlushes) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := makeRootDir(base); err != nil {
		t.Fatal(err)
	}
	r.take()
	return base
}

// TestPut_DirectoryOfAnotherProcess: a put into a directory that another
// process made flushes all that leads to it, once.
func TestPut_DirectoryOfAnotherProcess(t *testing.T) {
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	r := recordDirFlushes(t)
	leaveDirs(t, dir, "a/b")

	if err := l.Put("a/b/one", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "the first put", ".", "a")
	if err := l.Put("a/b/two", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "the second put")

	// Only what is new to this process costs a flush.
	leaveDirs(t, dir, "a/c")
	if err := l.Put("a/c/one", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "the put into the next directory", "a")
}

// TestPut_DirectoryMadeAgainByAnotherProcess: a directory that takes the place
// of one known to be durable is a new one, also with the inode of the old one.
func TestPut_DirectoryMadeAgainByAnotherProcess(t *testing.T) {
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	r := recordDirFlushes(t)
	if err := l.Put("a/one", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "the first put", ".")

	time.Sleep(50 * time.Millisecond) // the clock of the file system has steps
	if err := os.RemoveAll(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	leaveDirs(t, dir, "a")
	if err := l.Put("a/two", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "the put into the new directory", ".")
}

// TestArchive_DirectoryOfAnotherProcess: the source of an archive stays while
// the directories another process made for the copy are not durable.
func TestArchive_DirectoryOfAnotherProcess(t *testing.T) {
	const key = "logs/a/b/c"
	dir := t.TempDir()
	source, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, dir, 1)[0]
	putOldObject(t, source, key)
	mustAddPolicy(t, source, archivePolicy(destination))
	id, err := source.archiveID()
	if err != nil {
		t.Fatal(err)
	}
	leaveDirs(t, dir, filepath.Join(id, "logs/a/b"))

	r := recordDirFlushes(t)
	r.next(failFlush)
	source.processLifecycle(t.Context())
	requireSource(t, source, key, true)

	r.next(nil)
	r.take()
	source.processLifecycle(t.Context())
	requireSource(t, source, key, false)
	got := r.take()
	for _, parent := range []string{".", id, filepath.Join(id, "logs"), filepath.Join(id, "logs/a")} {
		if !slices.Contains(got, parent) {
			t.Errorf("the archive flushed %q, want %q among them", got, parent)
		}
	}
}

// TestConfigure_DirectoryOfAnotherProcess: the directories that lead to a store
// are durable when it opens.
func TestConfigure_DirectoryOfAnotherProcess(t *testing.T) {
	r := recordDirFlushes(t)
	base := durableTempDir(t, r)
	leaveDirs(t, base, "data/store")
	l := new(Local)
	t.Cleanup(l.Close)
	if err := l.Configure(map[string]string{"path": filepath.Join(base, "data", "store")}, noCreds); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "Configure", base, filepath.Join(base, "data"))
}

// TestBucket_OfAnotherProcess: a bucket that another process made is durable
// when it is handed out, and so is a bucket root made again.
func TestBucket_OfAnotherProcess(t *testing.T) {
	r := recordDirFlushes(t)
	base := durableTempDir(t, r)
	root := filepath.Join(base, "buckets")
	b, err := NewBuckets(map[string]string{settingBucketRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	r.take()
	open := func(what string, want ...string) {
		t.Helper()
		store, err := b.Bucket(t.Context(), "alpha")
		if err != nil {
			t.Fatal(err)
		}
		store.(*Local).Close()
		wantFlushes(t, r, what, want...)
	}
	leaveDirs(t, root, "alpha")
	open("Bucket", ".")
	open("Bucket of a known one")

	if err := os.Rename(root, root+".old"); err != nil {
		t.Fatal(err)
	}
	leaveDirs(t, root, "alpha")
	open("Bucket below a new root", base, ".")
}

// TestSyncDirsAbove_YoungDirectory: a directory is not taken for durable while
// one made after it could have the same time of birth.
func TestSyncDirsAbove_YoungDirectory(t *testing.T) {
	dir := t.TempDir()
	r := recordDirFlushes(t)
	dirClockStep = time.Hour
	leaveDirs(t, dir, "a")
	root := openTestRoot(t, dir)
	for range 2 {
		if err := syncDirsAbove(root, "a"); err != nil {
			t.Fatal(err)
		}
		wantFlushes(t, r, "syncDirsAbove", ".")
	}
}

// TestSyncDirsAbove_BehindALink: the parent by name of a directory behind a
// link is not the one that holds its entry, so the directory stays unknown.
func TestSyncDirsAbove_BehindALink(t *testing.T) {
	dir := t.TempDir()
	r := recordDirFlushes(t)
	leaveDirs(t, dir, "a/b")
	if err := os.Symlink("a/b", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	root := openTestRoot(t, dir)
	if err := syncDirsAbove(root, "link"); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "syncDirsAbove of the link", ".")
	if err := syncDirsAbove(root, "a/b"); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "syncDirsAbove of the directory", ".", "a")
}

// TestMakeRootDir_ParentThatCannotBeFlushed: a parent that this user may not
// read does not stop a store in a directory that is there. A new directory in
// it is refused, each time.
func TestMakeRootDir_ParentThatCannotBeFlushed(t *testing.T) {
	r := recordDirFlushes(t)
	closed := filepath.Join(durableTempDir(t, r), "closed")
	leaveDirs(t, closed, "store")
	r.next(func(name string) error {
		if name == closed {
			return &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
		}
		return nil
	})
	if err := makeRootDir(filepath.Join(closed, "store")); err != nil {
		t.Errorf("makeRootDir of a directory that is there = %v", err)
	}
	for range 2 {
		if err := makeRootDir(filepath.Join(closed, "new", "store")); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("makeRootDir of a new directory = %v, want the error of the flush", err)
		}
	}
	if _, err := os.Stat(filepath.Join(closed, "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat = %v after the refused call, want no directory", err)
	}
}

// TestDurableDirs_Bounded: the record of the durable directories does not grow
// without end.
func TestDurableDirs_Bounded(t *testing.T) {
	var d durableDirs
	for i := range uint64(maxDurableDirs + 1) {
		d.add(dirID{ino: i + 1, born: 1})
	}
	if len(d.ids) > maxDurableDirs {
		t.Errorf("%d directories are held, want at most %d", len(d.ids), maxDurableDirs)
	}
	if !d.has(dirID{ino: maxDurableDirs + 1, born: 1}) {
		t.Error("the last directory is not held")
	}
}
