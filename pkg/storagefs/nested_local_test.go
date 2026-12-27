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
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

// readNames returns the sorted names in the directory name.
func readNames(t *testing.T, sfs *storagefs.StorageFS, name string) []string {
	t.Helper()
	d, err := sfs.Open(name)
	if err != nil {
		t.Fatalf("Open(%q): %v", name, err)
	}
	defer func() { _ = d.Close() }()
	names, err := d.Readdirnames(-1)
	if err != nil {
		t.Fatalf("Readdirnames(%q): %v", name, err)
	}
	slices.Sort(names)
	return names
}

func TestNestedLocal_DirectoryLifecycle(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)

	if err := sfs.MkdirAll("docs/examples", 0750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeFiles(t, store, "docs/a.txt", "docs/examples/b.txt")

	for _, dir := range []string{"docs", "docs/examples"} {
		info, err := sfs.Stat(dir)
		if err != nil {
			t.Fatalf("Stat(%q): %v", dir, err)
		}
		if !info.IsDir() || info.Mode().Perm() != 0750 {
			t.Errorf("Stat(%q) mode = %v, want a directory with 0750", dir, info.Mode())
		}
	}
	if info, err := sfs.Stat("docs/examples/b.txt"); err != nil || info.IsDir() || info.Size() != int64(len("docs/examples/b.txt")) {
		t.Errorf("Stat(docs/examples/b.txt) = %v, %v, want a file with its size", info, err)
	}
	if got, want := readNames(t, sfs, "docs"), []string{"a.txt", "examples"}; !slices.Equal(got, want) {
		t.Errorf("names in docs = %q, want %q", got, want)
	}
	if got, want := readNames(t, sfs, "docs/examples"), []string{"b.txt"}; !slices.Equal(got, want) {
		t.Errorf("names in docs/examples = %q, want %q", got, want)
	}

	if err := sfs.Rename("docs", "manual"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	assertContent(t, store, "manual/examples/b.txt", "docs/examples/b.txt")
	assertKeys(t, store,
		"manual/.dir", "manual/a.txt", "manual/examples/.dir", "manual/examples/b.txt",
		".meta/manual/.dir", ".meta/manual/a.txt", ".meta/manual/examples/.dir", ".meta/manual/examples/b.txt")
	if info, err := sfs.Stat("manual/examples"); err != nil || info.Mode().Perm() != 0750 {
		t.Errorf("Stat(manual/examples) = %v, %v, want mode 0750", info, err)
	}

	if err := sfs.RemoveAll("manual"); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	assertKeys(t, store)
}

var oldTime = time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)

// putOldDirs writes directories as older versions did, with the metadata of
// each at .meta/<dir>, the mode 0700 and the time oldTime.
func putOldDirs(t *testing.T, store common.Storage, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		data, err := json.Marshal(map[string]any{
			"name": dir, "mode": os.ModeDir | 0700, "modTime": oldTime, "isDir": true,
		})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		putObjects(t, store, dir+"/.dir")
		if err := store.Put(".meta/"+dir, strings.NewReader(string(data))); err != nil {
			t.Fatalf("Put(.meta/%s): %v", dir, err)
		}
	}
}

// assertOldDir fails unless dir has the mode and the time of putOldDirs.
func assertOldDir(t *testing.T, sfs *storagefs.StorageFS, dir string) {
	t.Helper()
	info, err := sfs.Stat(dir)
	if err != nil {
		t.Fatalf("Stat(%q): %v", dir, err)
	}
	if info.Mode() != os.ModeDir|0700 || !info.ModTime().Equal(oldTime) {
		t.Errorf("Stat(%q) = %v %v, want mode 0700 and time %v", dir, info.Mode(), info.ModTime(), oldTime)
	}
}

func TestNestedLocal_OldStoreCreateBelow(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)
	putOldDirs(t, store, "docs", "notes")
	assertOldDir(t, sfs, "docs")

	if err := sfs.MkdirAll("docs/examples", 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeFiles(t, store, "notes/a.txt")

	assertOldDir(t, sfs, "docs")
	assertOldDir(t, sfs, "notes")
	assertKeys(t, store,
		"docs/.dir", "docs/examples/.dir", "notes/.dir", "notes/a.txt",
		".meta/docs/.dir", ".meta/docs/examples/.dir", ".meta/notes/.dir", ".meta/notes/a.txt")
}

func TestNestedLocal_OldStoreOperations(t *testing.T) {
	tests := []struct {
		name string
		run  func(sfs *storagefs.StorageFS) error
		want []string
	}{
		{"Chmod", func(sfs *storagefs.StorageFS) error { return sfs.Chmod("docs", 0711) },
			[]string{"docs/.dir", ".meta/docs/.dir"}},
		{"Chtimes", func(sfs *storagefs.StorageFS) error { return sfs.Chtimes("docs", oldTime, oldTime) },
			[]string{"docs/.dir", ".meta/docs/.dir"}},
		{"Rename", func(sfs *storagefs.StorageFS) error { return sfs.Rename("docs", "new") },
			[]string{"new/.dir", ".meta/new/.dir"}},
		{"Remove", func(sfs *storagefs.StorageFS) error { return sfs.Remove("docs") }, nil},
		{"RemoveAll", func(sfs *storagefs.StorageFS) error { return sfs.RemoveAll("docs") }, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, store := range []common.Storage{newRenameStore(t), memory.New()} {
				putOldDirs(t, store, "docs")
				if err := tt.run(storagefs.New(store)); err != nil {
					t.Fatalf("%T: %v", store, err)
				}
				assertKeys(t, store, slices.Clone(tt.want)...)
			}
		})
	}
}

// One old directory goes through every operation. The memory store also has an
// old directory below it, which a file store could never hold.
func TestNestedLocal_OldStoreLifecycle(t *testing.T) {
	tests := []struct {
		name    string
		store   common.Storage
		dirs    []string
		renamed []string
	}{
		{"local", newRenameStore(t), []string{"docs"},
			[]string{"new/.dir", ".meta/new/.dir"}},
		{"memory", memory.New(), []string{"docs", "docs/examples"},
			[]string{"new/.dir", "new/examples/.dir", ".meta/new/.dir", ".meta/new/examples"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sfs := storagefs.New(tt.store)
			putOldDirs(t, tt.store, tt.dirs...)
			for _, dir := range tt.dirs {
				assertOldDir(t, sfs, dir)
			}

			if err := sfs.Chmod("docs", 0711); err != nil {
				t.Fatalf("Chmod: %v", err)
			}
			if err := sfs.Rename("docs", "new"); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			assertKeys(t, tt.store, slices.Clone(tt.renamed)...)
			info, err := sfs.Stat("new")
			if err != nil {
				t.Fatalf("Stat(new): %v", err)
			}
			if info.Name() != "new" || info.Mode() != os.ModeDir|0711 {
				t.Errorf("Stat(new) = %q %v, want new with mode 0711", info.Name(), info.Mode())
			}
			if len(tt.dirs) > 1 {
				assertOldDir(t, sfs, "new/examples")
			}

			if err := sfs.RemoveAll("new"); err != nil {
				t.Fatalf("RemoveAll: %v", err)
			}
			assertKeys(t, tt.store)
		})
	}
}

func TestNestedLocal_ChmodAndChtimesKeepOneKey(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)
	if err := sfs.MkdirAll("docs/examples", 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := sfs.Chmod("docs", 0700); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if err := sfs.Chtimes("docs", oldTime, oldTime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	assertOldDir(t, sfs, "docs")
	assertKeys(t, store, "docs/.dir", "docs/examples/.dir", ".meta/docs/.dir", ".meta/docs/examples/.dir")
}

func TestNestedLocal_RemoveKeepsMetadataBelow(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)
	if err := sfs.MkdirAll("docs/examples", 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := sfs.Remove("docs"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	assertKeys(t, store, "docs/examples/.dir", ".meta/docs/examples/.dir")
}

func TestNestedLocal_RenameOntoOldDirectory(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)
	if err := sfs.MkdirAll("src/sub", 0750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	putOldDirs(t, store, "empty", "docs")

	// The metadata of src/sub goes below the old metadata file of empty.
	if err := sfs.Rename("src", "empty"); err != nil {
		t.Fatalf("Rename onto empty: %v", err)
	}
	if err := sfs.Rename("empty", "docs/moved"); err != nil {
		t.Fatalf("Rename below docs: %v", err)
	}
	assertOldDir(t, sfs, "docs")
	assertKeys(t, store,
		"docs/.dir", "docs/moved/.dir", "docs/moved/sub/.dir",
		".meta/docs/.dir", ".meta/docs/moved/.dir", ".meta/docs/moved/sub/.dir")
	if info, err := sfs.Stat("docs/moved"); err != nil || info.Name() != "moved" || info.Mode().Perm() != 0750 {
		t.Errorf("Stat(docs/moved) = %v, %v, want moved with mode 0750", info, err)
	}
}

// failReadPutStore fails while it writes one key, after the store has made the
// parent directories, as a full disk does.
type failReadPutStore struct {
	common.Storage
	key string
}

func (s *failReadPutStore) Put(key string, data io.Reader) error {
	if key == s.key {
		data = iotest.ErrReader(errInjected)
	}
	return s.Storage.Put(key, data)
}

func TestNestedLocal_WriteFailureKeepsOldMetadata(t *testing.T) {
	tests := []struct {
		name string
		run  func(sfs *storagefs.StorageFS) error
	}{
		{"Chmod", func(sfs *storagefs.StorageFS) error { return sfs.Chmod("docs", 0755) }},
		{"Mkdir below", func(sfs *storagefs.StorageFS) error { return sfs.Mkdir("docs/examples", 0755) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &failReadPutStore{Storage: newRenameStore(t), key: ".meta/docs/.dir"}
			sfs := storagefs.New(store)
			putOldDirs(t, store, "docs")

			if err := tt.run(sfs); !errors.Is(err, errInjected) {
				t.Fatalf("error = %v, want %v", err, errInjected)
			}
			assertOldDir(t, sfs, "docs")
			assertKeys(t, store, "docs/.dir", ".meta/docs")
		})
	}
}

func TestNestedLocal_DeleteFailureKeepsOldMetadata(t *testing.T) {
	store := &deleteThenFailStore{Storage: newRenameStore(t), key: ".meta/docs"}
	sfs := storagefs.New(store)
	putOldDirs(t, store, "docs")

	if err := sfs.Chmod("docs", 0755); !errors.Is(err, errInjected) {
		t.Fatalf("Chmod error = %v, want %v", err, errInjected)
	}
	assertOldDir(t, sfs, "docs")
	assertKeys(t, store, "docs/.dir", ".meta/docs")
}

// failGetStore fails Get for one key.
type failGetStore struct {
	common.Storage
	key string
}

func (s *failGetStore) Get(key string) (io.ReadCloser, error) {
	if key == s.key {
		return nil, errInjected
	}
	return s.Storage.Get(key)
}

func TestNestedLocal_ReadErrorIsReturned(t *testing.T) {
	for _, key := range []string{".meta/docs/.dir", ".meta/docs"} {
		t.Run(key, func(t *testing.T) {
			store := &failGetStore{Storage: newRenameStore(t), key: key}
			putOldDirs(t, store, "docs")

			if err := storagefs.New(store).Chmod("docs", 0755); !errors.Is(err, errInjected) {
				t.Errorf("Chmod error = %v, want %v", err, errInjected)
			}
			assertKeys(t, store, "docs/.dir", ".meta/docs")
		})
	}
}

func TestNestedLocal_RootListingHidesMetadata(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)
	if err := sfs.MkdirAll("docs/examples", 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := sfs.Mkdir("/", 0755); err != nil {
		t.Fatalf("Mkdir(/): %v", err)
	}
	if got := readNames(t, sfs, "/"); slices.Contains(got, ".meta") {
		t.Errorf("names in / = %q, want no .meta", got)
	}
}
