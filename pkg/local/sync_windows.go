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

//go:build windows

package local

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// syncDir does nothing, because Windows cannot flush a directory. The contents of
// a file are flushed before its rename, but the file system decides when the
// rename itself is on disk. After a power loss an object can so be the one from
// before the last write, and that write had returned without an error.
func syncDir(*os.Root, string) error {
	return nil
}

// isDiskFull reports whether the error says that the disk, or the share of it that the
// user can have, has no room for a new file.
func isDiskFull(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL) ||
		errors.Is(err, windows.ERROR_DISK_QUOTA_EXCEEDED)
}

// isNameTooLong reports whether the error says that the file system takes no name of
// this length. Windows has the same error for a name with a character that no file can
// have, and then there is no object with that name either.
func isNameTooLong(err error) bool {
	return errors.Is(err, windows.ERROR_INVALID_NAME) || errors.Is(err, windows.ERROR_FILENAME_EXCED_RANGE)
}

// identifyDirectory returns the identity of an open directory: the serial number
// of its volume and its file index.
func identifyDirectory(dir *os.Root) (directoryID, error) {
	handle, err := dir.Open(".")
	if err != nil {
		return directoryID{}, err
	}
	defer func() { _ = handle.Close() }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(handle.Fd()), &info); err != nil {
		return directoryID{}, err
	}
	return directoryID{
		volume: info.VolumeSerialNumber,
		file:   uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
	}, nil
}
