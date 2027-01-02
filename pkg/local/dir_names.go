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

// directoryPlace is the entry of a directory in its parent. A move keeps the identity of
// the directory and changes its place, and then another parent has to be flushed.
type directoryPlace struct {
	parent directoryName
	entry  string
}

// flushedNames holds the directories whose names this process has flushed. Like the
// object locks it belongs to the process, because two roots can overlap.
var flushedNames = nameMemory{limit: 1 << 16}

// nameMemory has the place of each directory at the last flush of its name. An earlier
// place does not count: a directory that came back to it has a new entry there. A full
// memory starts again, which costs a flush for each directory that is used after that.
type nameMemory struct {
	mu    sync.Mutex
	names map[directoryName]directoryPlace
	limit int
}

func (m *nameMemory) has(name directoryName, place directoryPlace) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	last, ok := m.names[name]
	return ok && last == place
}

func (m *nameMemory) add(name directoryName, place directoryPlace) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.names[name]; !ok && len(m.names) >= m.limit {
		m.names = nil
	}
	if m.names == nil {
		m.names = make(map[directoryName]directoryPlace)
	}
	m.names[name] = place
}

// flushName flushes the parent of dir, unless this process has flushed the name of dir
// at this place before. The name of a new directory is always flushed. The directory and
// its parent are identified before the flush, which so covers them also when another
// process removes the directory and creates a new one at the same time.
func flushName(root *os.Root, dir string, isNew bool) error {
	parent, parentKnown := nameOfDirectory(root, filepath.Dir(dir))
	name, known := nameOfDirectory(root, dir)
	known = known && parentKnown
	place := directoryPlace{parent: parent, entry: filepath.Base(dir)}
	if !isNew && known && flushedNames.has(name, place) {
		return nil
	}
	if err := flushParent(root, filepath.Dir(dir)); err != nil {
		return err
	}
	if known {
		flushedNames.add(name, place)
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
