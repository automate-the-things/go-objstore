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

//go:build darwin || freebsd || netbsd

package local

import "syscall"

// identifyDir returns the ID of the directory name.
func identifyDir(tree dirTree, name string) (dirID, error) {
	info, err := tree.Stat(name)
	if err != nil {
		return dirID{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return dirID{}, nil
	}
	id := dirID{dev: uint64(st.Dev), ino: uint64(st.Ino)}
	// A file system that does not know the time of birth gives 0 or -1.
	if st.Birthtimespec.Sec > 0 {
		id.born = st.Birthtimespec.Nano()
	}
	return id, nil
}
