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

// tryLockFile reports that the stores have no advisory file lock on this
// platform, so that no caller takes an unlocked file for a locked one. The
// policy file has a lock of its own on Windows, see lockFile.
func tryLockFile(*os.File, bool) (locked bool, err error) {
	return false, fmt.Errorf("%w: no advisory file lock on this platform", common.ErrNotSupported)
}
