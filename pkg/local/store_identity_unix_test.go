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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestIsStoreDirectory_ThroughEncryption: a store tells its own directory from
// another one, also below encrypted wrappers and by another name of the
// directory.
func TestIsStoreDirectory_ThroughEncryption(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	store := openStores(t, dir, 1)[0]
	for name, tc := range map[string]struct {
		store common.Storage
		depth int
		dir   string
		want  bool
	}{
		"plain":                       {store, 0, dir, true},
		"wrapped":                     {store, 1, dir, true},
		"wrapped twice":               {store, 2, dir, true},
		"wrapped, through a link":     {store, 1, link, true},
		"wrapped, another directory":  {store, 1, t.TempDir(), false},
		"wrapped, no directory set":   {New(), 1, dir, false},
		"wrapped, not a file storage": {memory.New(), 1, dir, false},
	} {
		t.Run(name, func(t *testing.T) {
			wrapped := tc.store
			for range tc.depth {
				wrapped = common.NewEncryptedStorage(wrapped, rotatedFactory("first"))
			}
			info, err := os.Stat(tc.dir)
			if err != nil {
				t.Fatal(err)
			}
			asker, ok := wrapped.(interface {
				IsStoreDirectory(dir fs.FileInfo) (bool, error)
			})
			if !ok {
				t.Fatalf("%T cannot tell its directory", wrapped)
			}
			if got, err := asker.IsStoreDirectory(info); err != nil || got != tc.want {
				t.Errorf("IsStoreDirectory() = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
