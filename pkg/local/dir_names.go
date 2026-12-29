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
	"sync"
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

// flushedNames holds the directories whose names this process has flushed. Like the
// object locks it belongs to the process, because two roots can overlap.
var flushedNames = nameMemory{limit: 1 << 16}

// nameMemory is a set of directories. A full one starts again, which costs a flush for
// each directory that is used after that.
type nameMemory struct {
	mu    sync.Mutex
	names map[directoryName]struct{}
	limit int
}

func (m *nameMemory) has(name directoryName) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.names[name]
	return ok
}

func (m *nameMemory) add(name directoryName) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.names == nil || len(m.names) >= m.limit {
		m.names = make(map[directoryName]struct{})
	}
	m.names[name] = struct{}{}
}

// flushName flushes the parent of dir, unless this process has flushed the name of dir
// before. The name of a new directory is always flushed. The directory is identified before the flush, which so covers it also when
// another process removes it and creates a new one at the same time.
func flushName(root *os.Root, dir string, isNew bool) error {
	name, known := nameOfDirectory(root, dir)
	if !isNew && known && flushedNames.has(name) {
		return nil
	}
	if err := flushParent(root, filepath.Dir(dir)); err != nil {
		return err
	}
	if known {
		flushedNames.add(name)
	}
	return nil
}

// flushNames makes the names of dir and of the directories above it durable. Another
// process can have created them without having flushed their names yet, and this
// process cannot see that. The caller holds a file in dir, so no delete prunes it.
func flushNames(root *os.Root, dir string) error {
	for ; dir != "." && dir != "" && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
		if err := flushName(root, dir, false); err != nil {
			return err
		}
	}
	return nil
}
