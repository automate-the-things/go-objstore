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

//go:build !windows

package local

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// syncRenamed makes the renames that gave files the names durable. The names
// are relative to root and in one directory, which it flushes: here a rename is
// a change of the directory.
func syncRenamed(root *os.Root, names ...string) error {
	if len(names) == 0 {
		return nil
	}
	err := syncDirectory(root, filepath.Dir(names[0]))
	if errors.Is(err, fs.ErrNotExist) {
		// A concurrent delete removed the renamed file and pruned the now
		// empty directory; there is nothing left to make durable.
		return nil
	}
	return err
}

// syncDirectory flushes the directory name, and so the entries in it.
func syncDirectory(tree dirTree, name string) error {
	d, err := tree.Open(name)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}
