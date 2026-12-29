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

package filelock

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// Lock takes the exclusive lock on the file. Without wait it returns
// ErrLocked when another open file has the lock.
func Lock(file *os.File, wait bool) error {
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK)
	if !wait {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	err := windows.LockFileEx(windows.Handle(file.Fd()), flags, 0, 1, 0, new(windows.Overlapped))
	if !wait && errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrLocked
	}
	return err
}

// HoldDir takes the exclusive hold on a directory below root and does not wait: it
// returns ErrLocked when somebody has it. The hold needs no room on the disk. It ends
// with release or with the process. Nothing keeps a caller out that does not ask.
//
// Windows has no lock for a directory. The hold is a named mutex that exists: nobody
// owns it, so any thread can give it back.
func HoldDir(root *os.Root, name string) (release func(), err error) {
	mutex, err := mutexName(root, name)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateMutex(nil, false, mutex)
	switch {
	case errors.Is(err, windows.ERROR_ALREADY_EXISTS):
		_ = windows.CloseHandle(handle)
		return nil, ErrLocked
	case errors.Is(err, windows.ERROR_ACCESS_DENIED): // it is there, from another user
		return nil, ErrLocked
	case err != nil:
		return nil, err
	}
	return func() { _ = windows.CloseHandle(handle) }, nil
}

// CheckDir returns ErrLocked when somebody holds the directory with HoldDir. A HoldDir
// at the same moment can fail, so its caller has to ask again.
func CheckDir(root *os.Root, name string) error {
	mutex, err := mutexName(root, name)
	if err != nil {
		return err
	}
	handle, err := windows.OpenMutex(windows.SYNCHRONIZE, false, mutex)
	switch {
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
		return nil
	case errors.Is(err, windows.ERROR_ACCESS_DENIED): // it is there, from another user
		return ErrLocked
	case err != nil:
		return err
	}
	_ = windows.CloseHandle(handle)
	return ErrLocked
}

// mutexName returns the name of the mutex for a directory. It has the identity of the
// directory, so every path that leads to the directory gives the same name.
func mutexName(root *os.Root, name string) (*uint16, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(dir.Fd()), &info); err != nil {
		return nil, err
	}
	return windows.UTF16PtrFromString(fmt.Sprintf(`Global\go-objstore-%08x-%08x%08x`,
		info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow))
}
