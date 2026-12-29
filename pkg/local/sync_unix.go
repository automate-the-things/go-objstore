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
	"io/fs"
	"os"
	"syscall"
)

// syncDir flushes a directory, so that a rename in it is durable.
func syncDir(root *os.Root, dir string) error {
	d, err := root.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// A concurrent delete removed the renamed file and pruned the now
		// empty directory; there is nothing left to make durable.
		return nil
	}
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

// isDiskFull reports whether the error says that the disk, or the share of it that the
// user can have, has no room for a new file.
func isDiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// identifyDirectory returns the identity of an open directory: its device and
// its inode.
func identifyDirectory(dir *os.Root) (directoryID, error) {
	info, err := dir.Stat(".")
	if err != nil {
		return directoryID{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return directoryID{}, nil
	}
	return directoryID{volume: stat.Dev, file: stat.Ino}, nil
}
