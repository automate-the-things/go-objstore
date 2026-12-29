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
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"testing"
)

const (
	renameOld     = "old"
	renameNew     = "new"
	renameContent = "content"

	recreatedContent = "of another writer"
)

var (
	errNotRecorded = errors.New("the change was not recorded")
	errNoAnswer    = errors.New("the storage does not answer")
)

// lateErrorStorage makes a change and then returns an error for it, as a
// store does whose change log cannot be written.
type lateErrorStorage struct {
	*mockStorage
	refuseDelete string // the delete of this key fails and changes nothing
	lateDelete   bool   // deletes return an error after the change
	recreate     string // another writer creates this key after its delete
	lateMetaPut  bool   // metadata writes return an error after the change
	existsErr    error  // Exists fails once a delete has returned an error
	deleteFailed bool
}

func (s *lateErrorStorage) Put(key string, data io.Reader) error {
	if err := s.mockStorage.Put(key, data); err != nil {
		return err
	}
	if s.lateMetaPut && strings.HasPrefix(key, metadataPrefix) {
		return errNotRecorded
	}
	return nil
}

func (s *lateErrorStorage) Delete(key string) error {
	if s.refuseDelete != "" && key == s.refuseDelete {
		s.deleteFailed = true
		return errNotRecorded
	}
	if err := s.mockStorage.Delete(key); err != nil {
		return err
	}
	if s.recreate != "" && key == s.recreate {
		if err := s.mockStorage.Put(key, strings.NewReader(recreatedContent)); err != nil {
			return err
		}
	}
	if s.lateDelete {
		s.deleteFailed = true
		return errNotRecorded
	}
	return nil
}

func (s *lateErrorStorage) Exists(ctx context.Context, key string) (bool, error) {
	if s.existsErr != nil && s.deleteFailed {
		return false, s.existsErr
	}
	return s.mockStorage.Exists(ctx, key)
}

// eachRename runs the test for a file and for a directory, both named
// renameOld. dataKey gives the key that holds the object of a name.
func eachRename(t *testing.T, test func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string)) {
	t.Helper()
	t.Run("file", func(t *testing.T) {
		storage := &lateErrorStorage{mockStorage: newMockStorage()}
		sfs := New(storage)
		f, err := sfs.Create(renameOld)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, err := f.Write([]byte(renameContent)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		test(t, sfs, storage, func(name string) string { return name })
	})
	t.Run("directory", func(t *testing.T) {
		storage := &lateErrorStorage{mockStorage: newMockStorage()}
		sfs := New(storage)
		if err := sfs.Mkdir(renameOld, 0o700); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		test(t, sfs, storage, func(name string) string { return path.Join(name, dirMarker) })
	})
}

// requireKeys checks which of the keys the storage holds.
func requireKeys(t *testing.T, storage *lateErrorStorage, want map[string]bool) {
	t.Helper()
	for key, exists := range want {
		got, err := storage.mockStorage.Exists(context.Background(), key)
		if err != nil {
			t.Fatalf("Exists(%q): %v", key, err)
		}
		if got != exists {
			t.Errorf("Exists(%q) = %v, want %v", key, got, exists)
		}
	}
}

// requireMoved checks that the object and its metadata have only the new name.
func requireMoved(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string, wantMode string) {
	t.Helper()
	requireKeys(t, storage, map[string]bool{
		dataKey(renameOld):         false,
		dataKey(renameNew):         true,
		metadataPrefix + renameOld: false,
		metadataPrefix + renameNew: true,
	})
	info, err := sfs.Stat(renameNew)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Name() != renameNew || info.Mode().String() != wantMode {
		t.Errorf("Stat = %s %s, want %s %s", info.Name(), info.Mode(), renameNew, wantMode)
	}
}

func modeOf(t *testing.T, sfs *StorageFS, name string) string {
	t.Helper()
	info, err := sfs.Stat(name)
	if err != nil {
		t.Fatalf("Stat(%q): %v", name, err)
	}
	return info.Mode().String()
}

// A delete that was made and returned an error leaves the new name as the only
// copy, so the rename keeps it and finishes.
func TestRenameKeepsNewObjectWhenOldIsGone(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		mode := modeOf(t, sfs, renameOld)
		storage.lateDelete = true
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		requireMoved(t, sfs, storage, dataKey, mode)
	})
}

// When the storage does not say whether the old object is there, both stay.
func TestRenameKeepsBothWhenCheckFails(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		storage.refuseDelete = dataKey(renameOld)
		storage.existsErr = errNoAnswer
		err := sfs.Rename(renameOld, renameNew)
		if !errors.Is(err, errNotRecorded) || !errors.Is(err, errNoAnswer) {
			t.Fatalf("Rename = %v, want %v and %v", err, errNotRecorded, errNoAnswer)
		}
		requireKeys(t, storage, map[string]bool{
			dataKey(renameOld):         true,
			dataKey(renameNew):         true,
			metadataPrefix + renameOld: true,
		})
	})
}

// A delete that changed nothing leaves the object under both names, each with
// its metadata.
func TestRenameKeepsBothWhenOldStays(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		mode := modeOf(t, sfs, renameOld)
		storage.refuseDelete = dataKey(renameOld)
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		requireKeys(t, storage, map[string]bool{
			dataKey(renameOld):         true,
			dataKey(renameNew):         true,
			metadataPrefix + renameOld: true,
			metadataPrefix + renameNew: true,
		})
		if got := modeOf(t, sfs, renameNew); got != mode {
			t.Errorf("mode of the new name = %s, want %s", got, mode)
		}
	})
}

// Another writer creates the old name again after the delete was made. The
// lookup then finds the object of that writer, and the copy under the new name
// is the only one of the renamed object.
func TestRenameKeepsCopyWhenOldIsCreatedAgain(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		want := storedBytes(t, storage, dataKey(renameOld))
		storage.lateDelete = true
		storage.recreate = dataKey(renameOld)
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		if got := storedBytes(t, storage, dataKey(renameNew)); got != want {
			t.Errorf("new object = %q, want %q", got, want)
		}
		if got := storedBytes(t, storage, dataKey(renameOld)); got != recreatedContent {
			t.Errorf("old object = %q, want %q", got, recreatedContent)
		}
	})
}

// storedBytes returns the content that the storage holds under key.
func storedBytes(t *testing.T, storage *lateErrorStorage, key string) string {
	t.Helper()
	body, err := storage.Get(key)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	return string(data)
}

// A metadata write that was made and returned an error does not leave the old
// metadata behind.
func TestRenameMovesMetadataWhenWriteReportsLate(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		mode := modeOf(t, sfs, renameOld)
		storage.lateMetaPut = true
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		requireMoved(t, sfs, storage, dataKey, mode)
	})
}
