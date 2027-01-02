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
	"os"
	"syscall"
)

// lockFile waits for the exclusive advisory lock on file. It ends when file is
// closed, also when the process dies.
func lockFile(file *os.File) error {
	conn, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var lockErr error
	if err := conn.Control(func(fd uintptr) {
		for {
			lockErr = syscall.Flock(int(fd), syscall.LOCK_EX)
			if !errors.Is(lockErr, syscall.EINTR) {
				return
			}
		}
	}); err != nil {
		return err
	}
	if lockErr != nil {
		return &os.PathError{Op: "flock", Path: file.Name(), Err: lockErr}
	}
	return nil
}

// tryLockFile makes one attempt to take the advisory lock on file, exclusive
// or shared, and does not wait: a lock someone else holds is false with no
// error. The lock ends when file is closed, also when the process dies.
func tryLockFile(file *os.File, exclusive bool) (locked bool, err error) {
	conn, err := file.SyscallConn()
	if err != nil {
		return false, err
	}
	how := syscall.LOCK_SH | syscall.LOCK_NB
	if exclusive {
		how = syscall.LOCK_EX | syscall.LOCK_NB
	}
	var lockErr error
	if err := conn.Control(func(fd uintptr) {
		for {
			lockErr = syscall.Flock(int(fd), how)
			if !errors.Is(lockErr, syscall.EINTR) {
				return
			}
		}
	}); err != nil {
		return false, err
	}
	if errors.Is(lockErr, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if lockErr != nil {
		return false, &os.PathError{Op: "flock", Path: file.Name(), Err: lockErr}
	}
	return true, nil
}

// tryLockPolicyFile makes one attempt to take the lock that lockFile waits for.
func tryLockPolicyFile(file *os.File) (locked bool, err error) {
	return tryLockFile(file, true)
}

// lockPoliciesToRemove does nothing: removeStoreLock takes the locks of the
// policy files with the others, and a second one here would be in its way.
func lockPoliciesToRemove(*os.Root, string, []string) (release func(), err error) {
	return func() {}, nil
}
