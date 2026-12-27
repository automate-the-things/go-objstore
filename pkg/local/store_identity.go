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
	"io/fs"
	"os"
)

// IsStoreDirectory reports whether the directory that dir describes is the one
// that holds the objects of this store. The answer is false for a store whose
// directory cannot be opened. The wrapper of common.NewEncryptedStorage passes
// the question on, so it can be asked without access to the wrapped store.
func (l *Local) IsStoreDirectory(dir fs.FileInfo) (bool, error) {
	root, err := l.fsRoot()
	if err != nil {
		return false, nil //nolint:nilerr // without a directory it is not this one
	}
	own, err := root.Stat(".")
	if err != nil {
		return false, err
	}
	return os.SameFile(own, dir), nil
}
