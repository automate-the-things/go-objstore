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

package storagefs

import (
	"os"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// lifecycleFileSystem gives a StorageFS the OpenFile signature of
// common.FileSystem. Remove, Rename and ReplacesInPlace are those of the
// StorageFS.
type lifecycleFileSystem struct {
	*StorageFS
}

var _ common.InPlaceFileSystem = lifecycleFileSystem{}

// NewLifecycleFileSystem returns fs as the common.FileSystem that
// common.NewPersistentLifecycleManager keeps its policy file on. It returns
// nil, which the manager refuses, when fs is nil.
func NewLifecycleFileSystem(fs *StorageFS) common.FileSystem {
	if fs == nil {
		return nil
	}
	return lifecycleFileSystem{StorageFS: fs}
}

// OpenFile opens a file with the specified flag and perm.
func (l lifecycleFileSystem) OpenFile(name string, flag int, perm os.FileMode) (common.LifecycleFile, error) {
	f, err := l.StorageFS.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return f, nil
}
