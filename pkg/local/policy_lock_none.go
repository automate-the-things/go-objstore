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

package local

import (
	"fmt"
	"os"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// lockFile refuses the lock: the platform has none, and two processes that
// change the policy file at the same moment could lose one of the changes.
func lockFile(*os.File) error {
	return fmt.Errorf("%w: no file lock for the lifecycle policy file on this platform", common.ErrNotSupported)
}

// tryLockPolicyFile refuses the lock as lockFile does.
func tryLockPolicyFile(file *os.File) (locked bool, err error) {
	return false, lockFile(file)
}

// lockPoliciesToRemove does nothing: nobody can hold the lock of a policy file.
func lockPoliciesToRemove(*os.Root, string, []string) (release func(), err error) {
	return func() {}, nil
}
