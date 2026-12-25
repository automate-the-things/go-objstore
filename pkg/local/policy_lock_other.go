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

//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package local

import (
	"fmt"
	"os"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// lockFile does nothing: the standard library has no advisory file lock on
// this platform. Two processes that change the policy file at the same moment
// can lose one of the changes there.
func lockFile(*os.File) error { return nil }

// tryLockFile reports that the platform has no advisory file lock, so that no
// caller takes an unlocked file for a locked one.
func tryLockFile(*os.File, bool) (locked bool, err error) {
	return false, fmt.Errorf("%w: no advisory file lock on this platform", common.ErrNotSupported)
}
