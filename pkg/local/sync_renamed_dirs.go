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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

// A new directory is an entry in its parent, and only a flush of the parent
// makes that entry survive a power failure. The flush of an object's own
// directory does not: the object would be lost with a directory above it.

// dirTree is where directories are made: an *os.Root, or osTree for names
// outside any root.
type dirTree interface {
	Stat(name string) (fs.FileInfo, error)
	Mkdir(name string, perm os.FileMode) error
	Open(name string) (*os.File, error)
}

// osTree is the dirTree of the names the os package takes.
type osTree struct{}

func (osTree) Stat(name string) (fs.FileInfo, error)     { return os.Stat(name) }
func (osTree) Mkdir(name string, perm os.FileMode) error { return os.Mkdir(name, perm) }
func (osTree) Open(name string) (*os.File, error)        { return os.Open(name) }

// syncNewDir flushes the directory parent, in which a directory was made. Tests
// replace it to see the flushes or to make one fail.
var syncNewDir = syncDirectory

// unsyncedDirs holds the directories of this process with an entry for a new
// directory that is not flushed yet, or whose flush failed. A writer that finds
// a directory another writer has just made flushes these too.
type unsyncedDirs struct {
	mu   sync.Mutex
	dirs []*unsyncedDir
}

type unsyncedDir struct {
	info   fs.FileInfo
	failed bool // its flush failed, so nobody is about to flush it
}

// unsynced is shared by all stores: several can be on one directory.
var unsynced unsyncedDirs

func (u *unsyncedDirs) add(info fs.FileInfo) *unsyncedDir {
	u.mu.Lock()
	defer u.mu.Unlock()
	d := &unsyncedDir{info: info}
	u.dirs = append(u.dirs, d)
	return d
}

func (u *unsyncedDirs) empty() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.dirs) == 0
}

func (u *unsyncedDirs) has(info fs.FileInfo) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.ContainsFunc(u.dirs, func(d *unsyncedDir) bool { return os.SameFile(d.info, info) })
}

// failed returns the entries of the directory whose flush failed.
func (u *unsyncedDirs) failed(info fs.FileInfo) []*unsyncedDir {
	u.mu.Lock()
	defer u.mu.Unlock()
	var failed []*unsyncedDir
	for _, d := range u.dirs {
		if d.failed && os.SameFile(d.info, info) {
			failed = append(failed, d)
		}
	}
	return failed
}

func (u *unsyncedDirs) remove(dirs ...*unsyncedDir) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.dirs = slices.DeleteFunc(u.dirs, func(d *unsyncedDir) bool { return slices.Contains(dirs, d) })
}

// keepFailed leaves one entry for the directory of d, for the next writer below
// it to flush.
func (u *unsyncedDirs) keepFailed(d *unsyncedDir) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.dirs = slices.DeleteFunc(u.dirs, func(o *unsyncedDir) bool {
		return o != d && o.failed && os.SameFile(o.info, d.info)
	})
	d.failed = true
}

// changeParent calls change, which makes a directory in parent, and flushes
// parent. The directory counts as unsynced from before the change until the
// flush has succeeded.
func changeParent(tree dirTree, parent string, change func() error) error {
	info, err := tree.Stat(parent)
	if err != nil {
		return err
	}
	entry := unsynced.add(info)
	if err := change(); err != nil {
		unsynced.remove(entry)
		return err
	}
	// This flush covers what was there before it began, and no more.
	covered := append(unsynced.failed(info), entry)
	err = syncNewDir(tree, parent)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		unsynced.keepFailed(entry)
		return err
	}
	// A parent that is gone took the new directory with it.
	unsynced.remove(covered...)
	return err
}

// dirChain returns dir and the directories above it, the topmost first.
func dirChain(dir string) []string {
	chain := []string{dir}
	for parent := filepath.Dir(dir); parent != dir; parent = filepath.Dir(dir) {
		chain = append(chain, parent)
		dir = parent
	}
	slices.Reverse(chain)
	return chain
}

// makeDirs is MkdirAll that also flushes the parent of every directory it
// makes, from the first one that existed down. A directory that another writer
// makes between the look and the mkdir counts as made here.
func makeDirs(tree dirTree, dir string) error {
	if info, err := tree.Stat(dir); err == nil && info.IsDir() {
		return nil
	}
	chain := dirChain(dir)
	for i, child := range chain {
		info, err := tree.Stat(child)
		if err == nil && !info.IsDir() {
			return &fs.PathError{Op: "mkdir", Path: child, Err: syscall.ENOTDIR}
		}
		if err == nil {
			continue
		}
		if i == 0 || !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := changeParent(tree, chain[i-1], func() error {
			err := tree.Mkdir(child, 0750)
			if errors.Is(err, fs.ErrExist) {
				// A link that leads nowhere has the name too.
				_, err = tree.Stat(child)
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// syncDirsAbove flushes every directory above dir that has an unsynced new
// directory. With dir in use, so that nobody removes it, all that leads to it is
// durable afterwards, whichever writer of this process made it.
func syncDirsAbove(tree dirTree, dir string) error {
	if unsynced.empty() {
		return nil
	}
	chain := dirChain(dir)
	for _, parent := range chain[:len(chain)-1] {
		info, err := tree.Stat(parent)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed by a concurrent delete, with all below it
		}
		if err != nil {
			return err
		}
		if !unsynced.has(info) {
			continue
		}
		err = changeParent(tree, parent, func() error { return nil })
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// syncPublished makes the renames that gave files the names durable, and with
// them the directories that lead there. The names are relative to root and in
// one directory.
func syncPublished(root *os.Root, names ...string) error {
	if err := syncRenamed(root, names...); err != nil || len(names) == 0 {
		return err
	}
	return syncDirsAbove(root, filepath.Dir(names[0]))
}

// makeRootDir makes the directory of a store or of the buckets, with every
// missing directory above it, durably.
func makeRootDir(dir string) error {
	dir, err := realDir(dir)
	if err != nil {
		return err
	}
	if err := makeDirs(osTree{}, dir); err != nil {
		return err
	}
	return syncDirsAbove(osTree{}, dir)
}
