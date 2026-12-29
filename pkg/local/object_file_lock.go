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

	"github.com/jeremyhahn/go-objstore/internal/filelock"
)

// settingSingleProcess says with "true" that no other process changes the store.
// The store then works on a platform or a file system without file locks.
const settingSingleProcess = "singleProcess"

// lockObjectFile takes the lock on an open lock file and waits for it. Tests
// replace it.
var lockObjectFile = func(file *os.File) error { return filelock.Lock(file, true) }

// errNoLockFile reports that the lock file of an object cannot be created. The
// lock itself has not been tried.
var errNoLockFile = errors.New("the lock file of the object cannot be opened")

// lockChange takes the write side of the lock of the object and then its lock file,
// which every process that changes the object takes. So one writer at a time uses the
// waiting names of the object, settles what an earlier one left and replaces its two
// files. The process that ends gives the lock back.
func (l *Local) lockChange(dir *objectDir, key string) (release func(), err error) {
	dir.lock.Lock()
	if l.singleProcess {
		return dir.lock.Unlock, nil
	}
	unlock, err := holdLockFile(dir.Root, lockName(filepath.Base(rootName(key))))
	if err != nil {
		dir.lock.Unlock()
		return nil, dir.checked(err)
	}
	return func() {
		unlock()
		dir.lock.Unlock()
	}, nil
}

// lockDelete is lockChange for the removal of a body. When the lock file cannot be
// created, the removal goes on with the lock of this process: a full disk must not
// stop it. It then removes the body last, so a put of another process at the same
// time fails or is removed as well, and no body stays with the sidecar of another.
func (l *Local) lockDelete(dir *objectDir, key string) (release func(), err error) {
	release, err = l.lockChange(dir, key)
	if errors.Is(err, errNoLockFile) || errors.Is(err, errDirectoryReplaced) {
		dir.lock.Lock()
		return dir.lock.Unlock, nil
	}
	return release, err
}

// lockName returns the name of the lock file of an object. It is beside the object,
// so every path that leads to the object leads to it. ValidateKey refuses it as a
// key, a listing leaves it out, and it is as long as the waiting names.
func lockName(base string) string {
	return tmpFilePrefix + base + ".lock"
}

// holdLockFile creates the lock file when it is missing and waits for its lock. The
// holder removes the file, so a call that waited for a removed one starts again.
func holdLockFile(dir *os.Root, name string) (release func(), err error) {
	for {
		file, err := dir.OpenFile(name, os.O_RDWR|os.O_CREATE, 0600)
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
