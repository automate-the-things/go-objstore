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
	"io"
	"os"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

var errInjected = errors.New("injected error")

// newRenameStore returns a local store in a temporary directory.
func newRenameStore(t *testing.T) common.Storage {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return store
}

// putObjects puts each key with its own name as the content.
func putObjects(t *testing.T, store common.Storage, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if err := store.Put(key, strings.NewReader(key)); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
	}
}

// assertContent fails unless the object at key holds want.
func assertContent(t *testing.T, store common.Storage, key, want string) {
	t.Helper()
	r, err := store.Get(key)
	if err != nil {
		t.Errorf("Get(%q): %v", key, err)
		return
	}
	defer func() { _ = r.Close() }()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Errorf("ReadAll(%q): %v", key, err)
		return
	}
	if string(got) != want {
		t.Errorf("content of %q = %q, want %q", key, got, want)
	}
}

// assertNoKeys fails when the store holds a key below prefix.
func assertNoKeys(t *testing.T, store common.Storage, prefix string) {
	t.Helper()
	keys, err := store.List(prefix)
	if err != nil {
		t.Fatalf("List(%q): %v", prefix, err)
	}
	if len(keys) != 0 {
		t.Errorf("keys below %q = %q, want none", prefix, keys)
	}
}

// deleteThenFailStore removes the object at key and then returns an error, as
// a timeout after the delete does.
type deleteThenFailStore struct {
	common.Storage
	key string
}

func (s *deleteThenFailStore) Delete(key string) error {
	if err := s.Storage.Delete(key); err != nil {
		return err
	}
	if key == s.key {
		return errInjected
	}
	return nil
}

func TestRename_SameNameKeepsFile(t *testing.T) {
	store := newRenameStore(t)
	writeFiles(t, store, "a.txt")

	if err := storagefs.New(store).Rename("a.txt", "./a.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	assertContent(t, store, "a.txt", "a.txt")
	assertKeys(t, store, "a.txt", ".meta/a.txt")
}

func TestRename_DeleteFailureKeepsNewFile(t *testing.T) {
	store := &deleteThenFailStore{Storage: newRenameStore(t), key: "old.txt"}
	writeFiles(t, store, "old.txt")

	if err := storagefs.New(store).Rename("old.txt", "new.txt"); !errors.Is(err, errInjected) {
		t.Fatalf("Rename error = %v, want %v", err, errInjected)
	}
	assertContent(t, store, "new.txt", "old.txt")
}

func TestRename_DirectoryMovesFiles(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)
	if err := sfs.Mkdir("old", 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	putObjects(t, store, "old/a.txt", "old/sub/b.txt", "older/c.txt")

	if err := sfs.Rename("old", "new"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	assertContent(t, store, "new/a.txt", "old/a.txt")
	assertContent(t, store, "new/sub/b.txt", "old/sub/b.txt")
	assertContent(t, store, "older/c.txt", "older/c.txt")
	assertNoKeys(t, store, "old/")
	if info, err := sfs.Stat("new"); err != nil || !info.IsDir() {
		t.Errorf("Stat(new) = %v, %v, want a directory", info, err)
	}
}

func TestRename_DirectoryKeepsFileMetadata(t *testing.T) {
	store := memory.New()
	sfs := storagefs.New(store)
	if err := sfs.Mkdir("old", 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	f, err := sfs.OpenFile("old/a.txt", os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if _, err := f.Write([]byte("content")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if err := sfs.Rename("old", "new"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	info, err := sfs.Stat("new/a.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode = %v, want 0600", info.Mode())
	}
	assertContent(t, store, "new/a.txt", "content")
	assertKeys(t, store, "new/.dir", "new/a.txt", ".meta/new/.dir", ".meta/new/a.txt")
}

func TestRename_DirectoryRefusals(t *testing.T) {
	tests := []struct {
		name    string
		newpath string
		want    error
	}{
		{"into itself", "old/sub", os.ErrInvalid},
		{"onto the root", ".", os.ErrInvalid},
		{"onto a directory with files", "full", os.ErrExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newRenameStore(t)
			sfs := storagefs.New(store)
			for _, dir := range []string{"old", "full"} {
				if err := sfs.Mkdir(dir, 0755); err != nil {
					t.Fatalf("Mkdir(%q): %v", dir, err)
				}
			}
			putObjects(t, store, "old/a.txt", "full/a.txt")

			if err := sfs.Rename("old", tt.newpath); !errors.Is(err, tt.want) {
				t.Errorf("Rename error = %v, want %v", err, tt.want)
			}
			assertContent(t, store, "old/a.txt", "old/a.txt")
			assertContent(t, store, "full/a.txt", "full/a.txt")
			assertKeys(t, store, "old/.dir", "old/a.txt", "full/.dir", "full/a.txt", ".meta/old/.dir", ".meta/full/.dir")
		})
	}
}

func TestRename_DirectoryOntoEmptyDirectory(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)
	for _, dir := range []string{"old", "empty"} {
		if err := sfs.Mkdir(dir, 0755); err != nil {
			t.Fatalf("Mkdir(%q): %v", dir, err)
		}
	}
	putObjects(t, store, "old/a.txt")

	if err := sfs.Rename("old", "empty"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	assertContent(t, store, "empty/a.txt", "old/a.txt")
	assertKeys(t, store, "empty/.dir", "empty/a.txt", ".meta/empty/.dir")
}

// failPutStore fails Put for one key.
type failPutStore struct {
	common.Storage
	key string
}

func (s *failPutStore) Put(key string, data io.Reader) error {
	if key == s.key {
		return errInjected
	}
	return s.Storage.Put(key, data)
}

func TestRename_DirectoryCopyFailureKeepsOldFiles(t *testing.T) {
	tests := []struct {
		failKey string
		left    []string // new keys that remain
	}{
		{"new/b.txt", nil},
		{"new/.dir", nil},
		{".meta/new/.dir", []string{"new/.dir"}},
	}
	for _, tt := range tests {
		t.Run(tt.failKey, func(t *testing.T) {
			store := &failPutStore{Storage: newRenameStore(t), key: tt.failKey}
			sfs := storagefs.New(store)
			if err := sfs.Mkdir("old", 0755); err != nil {
				t.Fatalf("Mkdir: %v", err)
			}
			putObjects(t, store, "old/a.txt", "old/b.txt", "old/c.txt")

			if err := sfs.Rename("old", "new"); !errors.Is(err, errInjected) {
				t.Fatalf("Rename error = %v, want %v", err, errInjected)
			}
			for _, key := range []string{"old/a.txt", "old/b.txt", "old/c.txt"} {
				assertContent(t, store, key, key)
			}
			assertKeys(t, store, append([]string{"old/.dir", "old/a.txt", "old/b.txt", "old/c.txt", ".meta/old/.dir"}, tt.left...)...)

			// A second try succeeds once the store works again.
			store.key = ""
			if err := sfs.Rename("old", "new"); err != nil {
				t.Fatalf("second Rename: %v", err)
			}
			assertKeys(t, store, "new/.dir", "new/a.txt", "new/b.txt", "new/c.txt", ".meta/new/.dir")
		})
	}
}

func TestRename_DirectoryDeleteFailureKeepsNewFiles(t *testing.T) {
	store := &deleteThenFailStore{Storage: newRenameStore(t), key: "old/a.txt"}
	sfs := storagefs.New(store)
	if err := sfs.Mkdir("old", 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	putObjects(t, store, "old/a.txt", "old/b.txt")

	if err := sfs.Rename("old", "new"); !errors.Is(err, errInjected) {
		t.Fatalf("Rename error = %v, want %v", err, errInjected)
	}
	assertContent(t, store, "new/a.txt", "old/a.txt")
	assertContent(t, store, "new/b.txt", "old/b.txt")
	if exists, err := store.Exists(t.Context(), "old/.dir"); err != nil || !exists {
		t.Errorf("Exists(old/.dir) = %v, %v, want true", exists, err)
	}
}
