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

//go:build !(unix || windows)

package local

import "os"

// isDiskFull returns false, because the answer has no use on this platform. It
// decides whether a call holds the directory of an object when the disk has no room
// for a lock file, and this platform has no such hold.
func isDiskFull(error) bool {
	return false
}

// isNameTooLong returns false, because this platform has no lock files.
func isNameTooLong(error) bool {
	return false
}

// identifyDirectory returns the zero value, because this platform does not give every
// directory an identity. Objects with the same file name then share a lock.
func identifyDirectory(*os.Root) (directoryID, error) {
	return directoryID{}, nil
}
