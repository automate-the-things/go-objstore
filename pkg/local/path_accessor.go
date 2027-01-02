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
	"os"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// LocalPath returns the absolute local-filesystem path that backs this
// storage. It satisfies common.PathAccessor so pool consumers that need a
// real OS path (e.g. qrdb's per-tenant Pebble DBs) can type-assert to the
// interface and obtain it.
//
// The path is set during Configure via the "path" setting; calling
// LocalPath before Configure returns the empty string.
func (l *Local) LocalPath() string {
	return l.path
}

// OpenRoot opens the directory that backs this storage. It is the one that the
// storage uses, also after its path was renamed or replaced or the working
// directory has changed. The caller closes the result, which does not close the
// storage. Before Configure the error is common.ErrPathNotSet.
func (l *Local) OpenRoot() (*os.Root, error) {
	root, err := l.fsRoot()
	if err != nil {
		return nil, err
	}
	return root.OpenRoot(".")
}

// Compile-time assertion that *Local satisfies common.PathAccessor. This
// guarantees the local backend remains a valid candidate for any pool
// wrapped by pool.LocalOnly.
var _ common.PathAccessor = (*Local)(nil)
