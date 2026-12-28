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

import "golang.org/x/sys/unix"

// identifyDir returns the ID of the directory name.
func identifyDir(tree dirTree, name string) (dirID, error) {
	d, err := tree.Open(name)
	if err != nil {
		return dirID{}, err
	}
	defer func() { _ = d.Close() }() // read-only
	conn, err := d.SyscallConn()
	if err != nil {
		return dirID{}, err
	}
	var st unix.Statx_t
	var serr error
	if err := conn.Control(func(fd uintptr) {
		serr = unix.Statx(int(fd), "", unix.AT_EMPTY_PATH, unix.STATX_INO|unix.STATX_BTIME, &st)
	}); err != nil {
		return dirID{}, err
	}
	if serr != nil {
		return dirID{}, nil // a kernel or a sandbox without the call
	}
	id := dirID{dev: unix.Mkdev(st.Dev_major, st.Dev_minor), ino: st.Ino}
	if st.Mask&unix.STATX_BTIME != 0 {
		id.born = st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
	}
	return id, nil
}
