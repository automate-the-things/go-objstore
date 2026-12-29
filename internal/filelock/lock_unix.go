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

package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Lock takes the exclusive lock on the file. The lock belongs to the open
// file, so two handles in one process exclude each other as well. Without wait it
// returns ErrLocked when another open file has the lock.
func Lock(file *os.File, wait bool) error {
	how := unix.LOCK_EX
	if !wait {
		how |= unix.LOCK_NB
	}
	return flock(file, how)
}

// HoldDir takes the exclusive hold on a directory below root and does not wait: it
// returns ErrLocked when somebody has it. The hold needs no room on the disk. It ends
// with release or with the process. Nothing keeps a caller out that does not ask.
func HoldDir(root *os.Root, name string) (release func(), err error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if err := flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return func() { _ = dir.Close() }, nil // gives the lock back
}

// CheckDir returns ErrLocked when somebody holds the directory with HoldDir. A HoldDir
// at the same moment can fail, so its caller has to ask again.
func CheckDir(root *os.Root, name string) error {
	dir, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }() // gives the lock back
	return flock(dir, unix.LOCK_SH|unix.LOCK_NB)
}

func flock(file *os.File, how int) error {
	for {
		err := unix.Flock(int(file.Fd()), how) // #nosec G115 -- a file descriptor fits in an int
		switch {
		case errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.EWOULDBLOCK):
			return ErrLocked
		default:
			return err
		}
	}
}
