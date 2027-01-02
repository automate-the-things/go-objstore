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

	"github.com/jeremyhahn/go-objstore/internal/wrappedstore"
)

// self returns the store. An unexported method is found on a type that embeds
// *Local too.
func (l *Local) self() *Local { return l }

// localStoreOf returns the local store that holds the objects of v, also when v
// is a wrapper of common.NewEncryptedStorage, and nil when there is none.
func localStoreOf(v any) *Local {
	for v != nil {
		if store, ok := v.(interface{ self() *Local }); ok {
			return store.self()
		}
		v = wrappedstore.Of(v)
	}
	return nil
}

// isStoreDirectory reports whether the directory that dir describes is the one
// that holds the objects of this store. The answer is false for a store whose
// directory cannot be opened.
func (l *Local) isStoreDirectory(dir fs.FileInfo) (bool, error) {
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
