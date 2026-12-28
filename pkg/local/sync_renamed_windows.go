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
)

// syncRenamed makes the renames that gave files the names durable. The names
// are relative to root. Windows refuses to flush a directory that is open for
// reading, which is the only way to open one with os, so it flushes each file
// under its new name. That needs write access to the file.
func syncRenamed(root *os.Root, names ...string) error {
	for _, name := range names {
		file, err := root.OpenFile(name, os.O_RDWR, 0)
		if errors.Is(err, fs.ErrNotExist) {
			// A concurrent delete removed the renamed file; there is nothing
			// left to make durable.
			continue
		}
		if err != nil {
			return err
		}
		if err := file.Sync(); err != nil {
			_ = file.Close()
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	return nil
}

// syncDirectory does nothing, since os cannot flush a directory here. NTFS keeps
// the changes to directories in one log, in order, so the flush in syncRenamed
// takes the earlier creation of the directories above the file with it.
func syncDirectory(dirTree, string) error { return nil }
