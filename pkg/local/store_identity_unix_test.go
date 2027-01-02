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
	"os"
	"path/filepath"
	"reflect"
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
			got := false
			if inner := localStoreOf(wrapped); inner != nil {
				if got, err = inner.isStoreDirectory(info); err != nil {
					t.Fatal(err)
				}
			}
			if got != tc.want {
				t.Errorf("isStoreDirectory() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestStoreIdentity_NotExported: neither a store nor its encrypted wrapper
// offers a caller a method that asks for the place of the objects or for the
// store below the encryption.
func TestStoreIdentity_NotExported(t *testing.T) {
	store := openStores(t, t.TempDir(), 1)[0]
	for name, v := range map[string]common.Storage{
		"plain":   store,
		"wrapped": common.NewEncryptedStorage(store, rotatedFactory("first")),
	} {
		for _, method := range []string{"IsStoreDirectory", "IsStoreInside"} {
			if _, ok := reflect.TypeOf(v).MethodByName(method); ok {
				t.Errorf("%s store: %s is exported", name, method)
			}
		}
	}
}
