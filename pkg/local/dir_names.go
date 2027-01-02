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
	"os"
	"path/filepath"
)

// directoryName tells a directory from every other one that has been at its place. A
// file system gives the inode of a removed directory to a new one, so the time of its
// creation belongs to it.
type directoryName struct {
	major, minor uint32
	inode        uint64
	seconds      int64
	nanoseconds  uint32
}

// flushNames makes the names of dir and of the directories above it durable. Another
// process can have created or moved them without having flushed their names yet, and this
// process cannot see that: a directory that was moved away and back is the same one at
// the same place, and its entry there is new. So each call flushes all of them. The
// caller holds a file in dir, so no delete prunes it.
func flushNames(root *os.Root, dir string) error {
	for ; dir != "." && dir != "" && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
		if err := flushParent(root, filepath.Dir(dir)); err != nil {
			return err
		}
	}
	return nil
}
