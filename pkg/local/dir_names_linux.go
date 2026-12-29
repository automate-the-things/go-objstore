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

	"golang.org/x/sys/unix"
)

// nameOfDirectory identifies a directory. It reports false when the file system does
// not tell the time at which the directory was created.
func nameOfDirectory(root *os.Root, dir string) (directoryName, bool) {
	handle, err := root.Open(dir)
	if err != nil {
		return directoryName{}, false
	}
	defer func() { _ = handle.Close() }()
	conn, err := handle.SyscallConn()
	if err != nil {
		return directoryName{}, false
	}
	const want = unix.STATX_INO | unix.STATX_BTIME
	var stat unix.Statx_t
	var serr error
	err = conn.Control(func(fd uintptr) {
		serr = unix.Statx(int(fd), "", unix.AT_EMPTY_PATH, want, &stat)
	})
	if err != nil || serr != nil || stat.Mask&want != want {
		return directoryName{}, false
	}
	return directoryName{
		major: stat.Dev_major, minor: stat.Dev_minor, inode: stat.Ino,
		seconds: stat.Btime.Sec, nanoseconds: stat.Btime.Nsec,
	}, true
}
