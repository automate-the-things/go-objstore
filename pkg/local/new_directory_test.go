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
	"sync"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var errFlush = errors.New("flush failed")

// dirFlushes records the directories flushed for a new entry. before, when set,
// runs first and can fail the flush.
type dirFlushes struct {
	mu     sync.Mutex
	names  []string
	before func(name string) error
}

// recordDirFlushes puts a recorder in the place of syncNewDir for the test, in
// which a directory counts as durable from its first flush on.
func recordDirFlushes(t *testing.T) *dirFlushes {
	t.Helper()
	if id, err := identifyDir(osTree{}, t.TempDir()); err != nil || id.born == 0 {
		t.Skipf("the file system tells no time of birth (%v), so every put flushes", err)
	}
	step := dirClockStep
	dirClockStep = 0
	t.Cleanup(func() { dirClockStep = step })
	r := new(dirFlushes)
	flush := syncNewDir
	syncNewDir = func(tree dirTree, name string) error {
		r.mu.Lock()
		r.names = append(r.names, name)
		before := r.before
		r.mu.Unlock()
		if before != nil {
			if err := before(name); err != nil {
				return err
			}
		}
		return flush(tree, name)
	}
	t.Cleanup(func() { syncNewDir = flush })
	return r
}

// next makes before the hook of the flushes from here on.
func (r *dirFlushes) next(before func(name string) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.before = before
}

// take returns the names recorded since the last call.
func (r *dirFlushes) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := r.names
	r.names = nil
	return names
}

func wantFlushes(t *testing.T, r *dirFlushes, what string, want ...string) {
	t.Helper()
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("%s flushed %q, want %q", what, got, want)
	}
}

func failFlush(string) error { return errFlush }

// TestPut_FlushesTheParentsOfNewDirectories: a put flushes the parent of every
// directory it makes, from the first one that existed down, and none when all
// of them are there.
func TestPut_FlushesTheParentsOfNewDirectories(t *testing.T) {
	l := openStores(t, t.TempDir(), 1)[0]
	r := recordDirFlushes(t)
	for _, put := range []struct {
		key  string
		want []string
	}{
		{"a/b/c/one", []string{".", "a", filepath.Join("a", "b")}},
		{"a/b/c/two", nil},
		{"a/b/c/one", nil},
		{"a/x/three", []string{"a"}},
		{"four", nil},
	} {
		if err := l.Put(put.key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		wantFlushes(t, r, "the put of "+put.key, put.want...)
	}
}

// TestPut_FailedDirectoryFlush: the put fails, and the next one below the
// directory flushes it before it succeeds, also through another store.
func TestPut_FailedDirectoryFlush(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	r := recordDirFlushes(t)
	r.next(failFlush)
	if err := stores[0].Put("a/b/one", strings.NewReader("x")); !errors.Is(err, errFlush) {
		t.Fatalf("Put = %v, want the error of the flush", err)
	}
	if exists, err := stores[0].Exists(t.Context(), "a/b/one"); err != nil || exists {
		t.Errorf("Exists = %v, %v after the failed put, want false", exists, err)
	}
	if err := stores[1].Put("a/two", strings.NewReader("x")); !errors.Is(err, errFlush) {
		t.Fatalf("Put = %v while the flush still fails, want its error", err)
	}
	r.next(nil)
	r.take()
	if err := stores[1].Put("a/two", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "the put after the failure", ".")
	if err := stores[0].Put("a/three", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "the put after the flush")
}

// TestPut_DirectoryAnotherWriterIsMaking: a put into a directory whose maker
// has not flushed it yet flushes it before it returns.
func TestPut_DirectoryAnotherWriterIsMaking(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	r := recordDirFlushes(t)
	reached, goOn := make(chan struct{}), make(chan struct{})
	r.next(func(string) error {
		close(reached)
		<-goOn
		return nil
	})
	first := make(chan error, 1)
	go func() { first <- stores[0].Put("a/one", strings.NewReader("x")) }()
	<-reached
	r.next(nil)
	r.take()
	err := stores[1].Put("a/two", strings.NewReader("x"))
	wantFlushes(t, r, "the second writer", ".")
	close(goOn)
	if err := errors.Join(err, <-first); err != nil {
		t.Fatal(err)
	}
}

// racingTree is a root in which another writer makes every directory just
// before the caller does.
type racingTree struct{ *os.Root }

func (r racingTree) Mkdir(name string, perm os.FileMode) error {
	if err := r.Root.Mkdir(name, perm); err != nil {
		return err
	}
	return r.Root.Mkdir(name, perm)
}

// TestMakeDirs_AnotherWriterIsFaster: a directory that appears between the look
// and the mkdir counts as new.
func TestMakeDirs_AnotherWriterIsFaster(t *testing.T) {
	r := recordDirFlushes(t)
	if err := makeDirs(racingTree{openTestRoot(t, t.TempDir())}, filepath.Join("a", "b")); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "makeDirs", ".", "a")
}

// TestMakeDirs_NameIsTaken: a file or a link that leads nowhere in the place of
// a directory is an error, and nothing is flushed for it.
func TestMakeDirs_NameIsTaken(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	r := recordDirFlushes(t)
	root := openTestRoot(t, dir)
	for _, name := range []string{"file", "link"} {
		if err := makeDirs(root, filepath.Join(name, "sub")); err == nil {
			t.Errorf("makeDirs below %s = nil, want an error", name)
		}
	}
	wantFlushes(t, r, "makeDirs")
}

// TestArchive_FailedDirectoryFlushKeepsTheSource: the source of an archive goes
// only when the directories of the copy are durable.
func TestArchive_FailedDirectoryFlushKeepsTheSource(t *testing.T) {
	const key = "logs/a/b/c"
	source, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, source, key)
	mustAddPolicy(t, source, archivePolicy(destination))

	r := recordDirFlushes(t)
	r.next(failFlush)
	source.processLifecycle(t.Context())
	if len(r.take()) == 0 {
		t.Error("the archive flushed no parent of a new directory")
	}
	requireSource(t, source, key, true)

	r.next(nil)
	source.processLifecycle(t.Context())
	requireSource(t, source, key, false)
}

// TestConfigure_FlushesTheParentsOfNewDirectories: the directory of a store and
// that of the buckets are durable too.
func TestConfigure_FlushesTheParentsOfNewDirectories(t *testing.T) {
	r := recordDirFlushes(t)
	base := durableTempDir(t, r)
	settings := map[string]string{"path": filepath.Join(base, "data", "store"), settingBucketRoot: filepath.Join(base, "buckets")}
	r.next(failFlush)
	l := new(Local)
	t.Cleanup(l.Close)
	if err := l.Configure(settings, noCreds); !errors.Is(err, errFlush) {
		t.Fatalf("Configure = %v, want the error of the flush", err)
	}
	r.next(nil)
	r.take()
	if err := l.Configure(settings, noCreds); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "Configure after a failed flush", base, filepath.Join(base, "data"), base)
	if err := l.Configure(settings, noCreds); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "Configure of what exists")
}

// TestCreateBucket_FlushesTheBucketRoot: a bucket is there after a power
// failure, and one that may not be is not left behind.
func TestCreateBucket_FlushesTheBucketRoot(t *testing.T) {
	b, root := newBuckets(t, nil)
	r := recordDirFlushes(t)
	r.next(failFlush)
	if err := b.CreateBucket(t.Context(), "alpha"); !errors.Is(err, errFlush) {
		t.Fatalf("CreateBucket = %v, want the error of the flush", err)
	}
	if _, err := os.Stat(filepath.Join(root, "alpha")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat = %v after the failed call, want no bucket", err)
	}
	r.next(nil)
	r.take()
	if err := b.CreateBucket(t.Context(), "alpha"); err != nil {
		t.Fatal(err)
	}
	wantFlushes(t, r, "CreateBucket", ".")
	if err := b.CreateBucket(t.Context(), "alpha"); !errors.Is(err, common.ErrBucketAlreadyExists) {
		t.Errorf("CreateBucket = %v, want ErrBucketAlreadyExists", err)
	}
	wantFlushes(t, r, "CreateBucket of a bucket that exists")
}

// TestBucket_WhoseMakerIsNotDone: a bucket handed out while the call that makes
// it is still at work is durable already.
func TestBucket_WhoseMakerIsNotDone(t *testing.T) {
	b, _ := newBuckets(t, nil)
	r := recordDirFlushes(t)
	reached, goOn := make(chan struct{}), make(chan struct{})
	r.next(func(string) error {
		close(reached)
		<-goOn
		return nil
	})
	made := make(chan error, 1)
	go func() { made <- b.CreateBucket(t.Context(), "alpha") }()
	<-reached
	r.next(nil)
	r.take()
	store, err := b.Bucket(t.Context(), "alpha")
	wantFlushes(t, r, "Bucket", ".")
	close(goOn)
	if err := errors.Join(err, <-made); err != nil {
		t.Fatal(err)
	}
	store.(*Local).Close()
}
