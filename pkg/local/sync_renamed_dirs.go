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
	"time"
)

// A new directory is an entry in its parent, and only a flush of the parent
// makes that entry survive a power failure. The flush of an object's own
// directory does not: the object would be lost with a directory above it.
//
// A directory that is there tells nothing about that flush: another process may
// have made it and stopped. So a writer flushes the parents of every directory
// that leads to its object, unless this process has done so before.

// dirTree is where directories are made: an *os.Root, or osTree for names
// outside any root.
type dirTree interface {
	Stat(name string) (fs.FileInfo, error)
	Lstat(name string) (fs.FileInfo, error)
	Mkdir(name string, perm os.FileMode) error
	Remove(name string) error
	Open(name string) (*os.File, error)
}

// osTree is the dirTree of the names the os package takes.
type osTree struct{}

func (osTree) Stat(name string) (fs.FileInfo, error)     { return os.Stat(name) }
func (osTree) Lstat(name string) (fs.FileInfo, error)    { return os.Lstat(name) }
func (osTree) Mkdir(name string, perm os.FileMode) error { return os.Mkdir(name, perm) }
func (osTree) Remove(name string) error                  { return os.Remove(name) }
func (osTree) Open(name string) (*os.File, error)        { return os.Open(name) }

// syncNewDir flushes the directory parent, in which a directory was made. Tests
// replace it to see the flushes or to make one fail.
var syncNewDir = syncDirectory

// dirID tells a directory from every other one, also from a later one that the
// file system gave the same inode. The zero value is a directory that could not
// be identified.
type dirID struct {
	dev, ino uint64
	born     int64 // in nanoseconds; 0 when the file system does not tell
}

// dirClockStep is more than the step of the clock that file systems take the
// time of birth from. Two directories made within one step can have equal IDs.
var dirClockStep = 20 * time.Millisecond

// maxDurableDirs bounds the memory that durableDirs takes.
const maxDurableDirs = 1 << 16

// durableDirs holds the directories to which every entry that leads there was
// flushed by this process. It stays true while the directory exists, since none
// above it can be removed before it.
type durableDirs struct {
	mu  sync.Mutex
	ids map[dirID]struct{}
}

// durable is shared by all stores: several can be on one directory.
var durable durableDirs

func (d *durableDirs) has(id dirID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.ids[id]
	return ok
}

// add records id, unless a directory made later could have the same one.
func (d *durableDirs) add(id dirID) {
	if id.born == 0 || time.Since(time.Unix(0, id.born)) < dirClockStep {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ids == nil || len(d.ids) >= maxDurableDirs {
		d.ids = make(map[dirID]struct{})
	}
	d.ids[id] = struct{}{}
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

// makeDirs is MkdirAll that also flushes the parents of the directories that
// lead to one it makes. A directory that is there already is left to
// syncDirsAbove.
func makeDirs(tree dirTree, dir string) error {
	if info, err := tree.Stat(dir); err == nil && info.IsDir() {
		return nil
	}
	return makeDurableDirs(tree, dir)
}

// makeDurableDirs makes dir with every missing directory above it, and all that
// leads to it durable.
func makeDurableDirs(tree dirTree, dir string) error {
	chain := dirChain(dir)
	missing := len(chain) // the first directory that was not there
	var made []string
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
		missing = min(missing, i)
		err = tree.Mkdir(child, 0750)
		if err == nil {
			made = append(made, child)
			continue
		}
		if errors.Is(err, fs.ErrExist) {
			// Another writer was faster, or a link that leads nowhere has the
			// name.
			_, err = tree.Stat(child)
		}
		if err != nil {
			return err
		}
	}
	err := syncChain(tree, chain, missing)
	if errors.Is(err, fs.ErrPermission) {
		// The next call would find the directories there and could not tell that
		// nobody is able to flush them.
		for _, child := range slices.Backward(made) {
			_ = tree.Remove(child) // fails, as wanted, once it is in use
		}
	}
	return err
}

// syncDirsAbove makes the entries durable that lead to dir, whoever made them.
// The caller has a file in dir, so that nobody removes it. It costs no flush
// when this process has done it before.
func syncDirsAbove(tree dirTree, dir string) error {
	chain := dirChain(dir)
	return syncChain(tree, chain, len(chain))
}

// syncChain flushes the parents of the directories in chain, the topmost first,
// from below the last one that is known to be durable. The caller found the
// directories from chain[missing] on missing.
func syncChain(tree dirTree, chain []string, missing int) error {
	ids := make([]dirID, len(chain))
	first := len(chain) - 1
	for ; first >= 0; first-- {
		id, err := identifyDir(tree, chain[first])
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed by a concurrent delete, with all below it
		}
		if err != nil && !errors.Is(err, fs.ErrPermission) {
			return err
		}
		ids[first] = id
		if durable.has(id) {
			break
		}
		if first+1 < len(chain) && id.ino != 0 && ids[first+1].ino != 0 && id.dev != ids[first+1].dev {
			// chain[first+1] is where a file system is mounted. It was there
			// before the mount, so no store made it.
			first++
			break
		}
	}

	linked := false
	for i := max(first, 0) + 1; i < len(chain); i++ {
		err := syncNewDir(tree, chain[i-1])
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		// A user who may not read the parent cannot flush it. Nor can the store
		// have made a directory there: see makeDurableDirs.
		if err != nil && (i >= missing || !errors.Is(err, fs.ErrPermission)) {
			return err
		}
		// Behind a link the parent by name is not the one with the entry.
		info, err := tree.Lstat(chain[i])
		linked = linked || err != nil || info.Mode()&fs.ModeSymlink != 0
		if !linked {
			durable.add(ids[i])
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
	return makeDurableDirs(osTree{}, dir)
}
