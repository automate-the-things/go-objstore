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

//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package filelock

import (
	"errors"
	"os"
)

// Lock returns errors.ErrUnsupported, because this platform has no file locks.
func Lock(*os.File, bool) error {
	return errors.ErrUnsupported
}

// HoldDir returns errors.ErrUnsupported, because this platform has no file locks.
func HoldDir(*os.Root, string) (release func(), err error) {
	return nil, errors.ErrUnsupported
}

// CheckDir returns errors.ErrUnsupported, because this platform has no file locks.
func CheckDir(*os.Root, string) error {
	return errors.ErrUnsupported
}
