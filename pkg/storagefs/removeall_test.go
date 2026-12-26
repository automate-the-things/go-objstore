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

package storagefs_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

// newRemoveAllStore returns a local store in a temporary directory.
func newRemoveAllStore(t *testing.T) common.Storage {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return store
}

// writeFiles writes each name through StorageFS, so each gets metadata.
func writeFiles(t *testing.T, store common.Storage, names ...string) {
	t.Helper()
	sfs := storagefs.New(store)
	for _, name := range names {
		f, err := sfs.OpenFile(name, os.O_WRONLY|os.O_CREATE, 0644)
		if err != nil {
			t.Fatalf("OpenFile(%q): %v", name, err)
		}
		if _, err := f.Write([]byte(name)); err != nil {
			t.Fatalf("Write(%q): %v", name, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("Close(%q): %v", name, err)
		}
	}
}

// assertKeys fails unless the store holds exactly the keys in want.
func assertKeys(t *testing.T, store common.Storage, want ...string) {
	t.Helper()
	got, err := store.List("")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

func TestRemoveAll_LocalKeepsSiblings(t *testing.T) {
	store := newRemoveAllStore(t)
	writeFiles(t, store, "dir/a", "dir/sub/c", "dir2/b")

	if err := storagefs.New(store).RemoveAll("dir"); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	assertKeys(t, store, "dir2/b", ".meta/dir2/b")
}

func TestRemoveAll_SingleFile(t *testing.T) {
	store := newRemoveAllStore(t)
	writeFiles(t, store, "a.txt", "a.txt.bak")

	if err := storagefs.New(store).RemoveAll("a.txt"); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	assertKeys(t, store, "a.txt.bak", ".meta/a.txt.bak")
}

func TestRemoveAll_MissingName(t *testing.T) {
	store := newRemoveAllStore(t)
	writeFiles(t, store, "dir/a")

	if err := storagefs.New(store).RemoveAll("nothing"); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	assertKeys(t, store, "dir/a", ".meta/dir/a")
}

func TestRemoveAll_RefusesRoot(t *testing.T) {
	store := newRemoveAllStore(t)
	writeFiles(t, store, "dir/a")

	for _, name := range []string{"", "/", "."} {
		if err := storagefs.New(store).RemoveAll(name); !errors.Is(err, os.ErrInvalid) {
			t.Errorf("RemoveAll(%q) = %v, want %v", name, err, os.ErrInvalid)
		}
	}
	assertKeys(t, store, "dir/a", ".meta/dir/a")
}

// failDeleteStore fails Delete for one key.
type failDeleteStore struct {
	common.Storage
	key string
	err error
}

func (s *failDeleteStore) Delete(key string) error {
	if key == s.key {
		return s.err
	}
	return s.Storage.Delete(key)
}

func TestRemoveAll_ContinuesAfterDeleteError(t *testing.T) {
	store := newRemoveAllStore(t)
	writeFiles(t, store, "dir/a", "dir/b", "dir/c")
	failing := &failDeleteStore{Storage: store, key: "dir/a", err: errors.New("disk full")}

	if err := storagefs.New(failing).RemoveAll("dir"); !errors.Is(err, failing.err) {
		t.Errorf("RemoveAll = %v, want %v", err, failing.err)
	}
	assertKeys(t, store, "dir/a")
}

func TestReaddir_ShowsNamesEndingInDirMarker(t *testing.T) {
	store := newRemoveAllStore(t)
	for _, key := range []string{"d/.dir", "d/a.txt", "d/photos.dir"} {
		if err := store.Put(key, strings.NewReader("x")); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
	}

	d, err := storagefs.New(store).Open("d")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = d.Close() }()
	names, err := d.Readdirnames(-1)
	if err != nil {
		t.Fatalf("Readdirnames: %v", err)
	}
	slices.Sort(names)
	if want := []string{"a.txt", "photos.dir"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
}
