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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jeremyhahn/go-objstore/internal/filelock"
)

// settingSingleProcess says with "true" that no other process changes the store.
// The store then works on a platform or a file system without file locks.
const settingSingleProcess = "singleProcess"

// lockObjectFile takes the lock on an open lock file and waits for it. Tests
// replace it.
var lockObjectFile = func(file *os.File) error { return filelock.Lock(file, true) }

// openLockFile opens the lock file of an object and creates it when it is missing. Tests
// replace it.
var openLockFile = func(dir *os.Root, name string) (*os.File, error) {
	return dir.OpenFile(name, os.O_RDWR|os.O_CREATE, 0600)
}

// errNoLockFile reports that the lock file of an object cannot be opened. The
// lock itself has not been tried.
var errNoLockFile = errors.New("the lock file of the object cannot be opened")

// turn is the place of an object in this process that one change at a time has.
type turn struct {
	sync.Mutex
	users int // the calls that have the turn or wait for it
}

// turns has the turn of each object that a call changes now. An object has one of its
// own, so a change log can change other objects while it records.
var turns = struct {
	sync.Mutex
	of map[objectID]*turn
}{of: make(map[objectID]*turn)}

// takeTurn waits until no other call of this process changes the object. Without it
// each waiting call would keep a thread in the wait for the lock file.
func takeTurn(id objectID) (release func()) {
	turns.Lock()
	mine := turns.of[id]
	if mine == nil {
		mine = &turn{}
		turns.of[id] = mine
	}
	mine.users++
	turns.Unlock()
	mine.Lock()
	return func() {
		mine.Unlock()
		turns.Lock()
		defer turns.Unlock()
		if mine.users--; mine.users == 0 {
			delete(turns.of, id)
		}
	}
}

// lockChange holds an object for a change: the turn of the object in this process and
// then its lock file, which every process that changes the object takes. The call keeps
// both until the change is in the change log. So one writer at a time uses the waiting
// names of the object, settles what an earlier one left and replaces its two files, and
// the change log has the changes in the order in which they were made. The process that
// ends gives the lock back. objectLocks has the order of all locks.
func (l *Local) lockChange(dir *objectDir, key string) (release func(), err error) {
	leave := takeTurn(dir.id)
	if l.singleProcess {
		return leave, nil
	}
	unlock, err := holdLockFile(dir.Root, lockName(filepath.Base(rootName(key))))
	if err != nil {
		leave()
		return nil, dir.checked(err)
	}
	return func() {
		unlock()
		leave()
	}, nil
}

// lockDelete is lockChange for the removal of a body. A full disk must not stop that,
// so it goes on with the turn of this process when the disk has no room for the lock
// file. No other process has the lock then, because there is no file to lock. The
// removal takes the body last, so a put of another process that finds room at the same
// time fails or is removed as well, and no body stays with the sidecar of another.
//
// Any other error is returned: the lock file can be there, and another process can
// hold it.
func (l *Local) lockDelete(dir *objectDir, key string) (release func(), err error) {
	release, err = l.lockChange(dir, key)
	if !errors.Is(err, errNoLockFile) || !isDiskFull(err) {
		return release, err
	}
	if _, serr := dir.Lstat(lockName(filepath.Base(rootName(key)))); !errors.Is(serr, fs.ErrNotExist) {
		return nil, err
	}
	return takeTurn(dir.id), nil
}

// lockName returns the name of the lock file of an object. It is beside the object,
// so every path that leads to the object leads to it. ValidateKey refuses it as a
// key, a listing leaves it out, and it is as long as the waiting names.
func lockName(base string) string {
	return tmpFilePrefix + base + ".lock"
}

// isLockName reports whether a file name is the one of a lock file.
func isLockName(name string) bool {
	return strings.HasPrefix(name, tmpFilePrefix) && strings.HasSuffix(name, ".lock")
}

// removeUnusedLock removes a lock file that its holder has left. It takes the lock
// first and removes the file while it has the lock, as a holder does. So a call that
// waits for the lock finds that the file is gone and starts again. A lock file that a
// change holds stays, and that is no error.
func removeUnusedLock(root *os.Root, name string) error {
	file, err := root.OpenFile(name, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to remove an unused lock file: %w", err)
	}
	defer func() { _ = file.Close() }() // gives the lock back
	err = filelock.Lock(file, false)
	if errors.Is(err, filelock.ErrLocked) {
		return nil
	}
	current := false
	if err == nil {
		current, err = isNamed(root, file, name)
	}
	if err == nil && current {
		err = root.Remove(name)
	}
	if err != nil {
		return fmt.Errorf("failed to remove the unused lock file %q: %w", name, err)
	}
	return nil
}

// holdLockFile creates the lock file when it is missing and waits for its lock. The
// holder removes the file, so a call that waited for a removed one starts again.
func holdLockFile(dir *os.Root, name string) (release func(), err error) {
	for {
		file, err := openLockFile(dir, name)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errNoLockFile, err)
		}
		if err := lockObjectFile(file); err != nil {
			_ = file.Close()
			if errors.Is(err, errors.ErrUnsupported) {
				err = fmt.Errorf("%w; set %s to true when one process uses the store", err, settingSingleProcess)
			}
			return nil, fmt.Errorf("failed to lock the object: %w", err)
		}
		current, err := isNamed(dir, file, name)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("failed to lock the object: %w", err)
		}
		if current {
			return func() {
				_ = dir.Remove(name)
				_ = file.Close() // gives the lock back
			}, nil
		}
		_ = file.Close()
	}
}

// isNamed reports whether name still leads to the open file.
func isNamed(dir *os.Root, file *os.File, name string) (bool, error) {
	opened, err := file.Stat()
	if err != nil {
		return false, err
	}
	named, err := dir.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(opened, named), nil
}
