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

// Package policyfs keeps the lifecycle policy file of a
// common.PersistentLifecycleManager on a storagefs.StorageFS.
package policyfs

import (
	"os"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

// fileSystem gives a StorageFS the OpenFile signature of common.FileSystem.
// Remove, Rename and ReplacesInPlace are those of the StorageFS.
type fileSystem struct {
	*storagefs.StorageFS
}

// ReplacesInPlace makes the manager write its file in place.
var _ interface{ ReplacesInPlace() bool } = fileSystem{}

// New returns fs as the common.FileSystem that
// common.NewPersistentLifecycleManager keeps its policy file on. It returns
// nil, which the manager refuses, when fs is nil.
func New(fs *storagefs.StorageFS) common.FileSystem {
	if fs == nil {
		return nil
	}
	return fileSystem{StorageFS: fs}
}

// OpenFile opens a file with the specified flag and perm.
func (f fileSystem) OpenFile(name string, flag int, perm os.FileMode) (common.LifecycleFile, error) {
	file, err := f.StorageFS.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return file, nil
}
