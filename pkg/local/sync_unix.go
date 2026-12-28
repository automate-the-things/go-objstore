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
	"os"
	"syscall"
)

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
