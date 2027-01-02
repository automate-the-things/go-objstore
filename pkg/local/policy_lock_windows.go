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
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// lockFile waits for the exclusive lock on file. It ends when file is closed,
// also when the process dies.
func lockFile(file *os.File) error {
	return lockFileEx(file, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

// lockFileEx locks all of file.
func lockFileEx(file *os.File, flags uint32) error {
	conn, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var lockErr error
	if err := conn.Control(func(fd uintptr) {
		lockErr = windows.LockFileEx(windows.Handle(fd), flags, 0, math.MaxUint32, math.MaxUint32, new(windows.Overlapped))
	}); err != nil {
		return err
	}
	if lockErr != nil {
		return &os.PathError{Op: "LockFileEx", Path: file.Name(), Err: lockErr}
	}
	return nil
}

// tryLockPolicyFile makes one attempt to take the lock that lockFile waits for,
// and does not wait: a lock someone else holds is false with no error.
func tryLockPolicyFile(file *os.File) (locked bool, err error) {
	err = lockFileEx(file, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}

// lockPoliciesToRemove takes the locks of the policy lock files names in dir, a
// directory below root, before they are removed. It does not wait: when someone
// holds one, the error wraps common.ErrUnavailable. removeStoreLock does not
// take them here, because tryLockFile has no lock on this platform.
func lockPoliciesToRemove(root *os.Root, dir string, names []string) (release func(), err error) {
	var files []*os.File
	closeAll := func() {
		for _, file := range files {
			_ = file.Close()
		}
	}
	defer func() {
		if err != nil {
			closeAll()
		}
	}()
	for _, name := range names {
		name = filepath.Join(dir, name)
		file, err := root.OpenFile(name, os.O_RDWR, 0)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, file)
		locked, err := tryLockPolicyFile(file)
		if err != nil {
			return nil, err
		}
		if !locked {
			return nil, fmt.Errorf("%w: the store in %q is in use", common.ErrUnavailable, dir)
		}
		// Another call may have removed this file meanwhile; the one that has
		// the name now is then not the one locked here.
		named, err := isNamedFile(root, name, file)
		if err != nil {
			return nil, err
		}
		if !named {
			return nil, fmt.Errorf("%w: the store in %q is in use", common.ErrUnavailable, dir)
		}
	}
	return closeAll, nil
}
