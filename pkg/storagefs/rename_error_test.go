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
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	renameOld     = "old"
	renameNew     = "new"
	renameContent = "content"

	recreatedContent = "of another writer"
)

var errNotRecorded = errors.New("the change was not recorded")

// lateErrorStorage makes a change and then returns an error for it, as a
// store does whose change log cannot be written.
type lateErrorStorage struct {
	*mockStorage
	refuseDelete string                     // the delete of this key fails and changes nothing
	lateDelete   bool                       // deletes return an error after the change
	recreate     string                     // another writer creates this key after its delete
	latePut      string                     // the put of this key returns an error after the change
	refusePut    string                     // the put of this key fails and changes nothing
	afterPut     func()                     // runs before the put of latePut returns its error
	rivalPut     string                     // another writer stores the same content before the put of this key fails
	afterLookup  func()                     // runs once, after the next lookup of the metadata of an object
	beforeDelete func()                     // runs once, before the next delete
	afterDelete  func()                     // runs once, after the next delete that returns an error
	puts         int64                      // counts the puts, and gives each its time
	stored       map[string]common.Metadata // what the last put gave each key
}

func (s *lateErrorStorage) Put(key string, data io.Reader) error {
	return s.PutWithMetadata(context.Background(), key, data, &common.Metadata{})
}

// PutWithMetadata sets the size, the time and the ETag of metadata before it
// stores the object. As in the stores of this module, puts of the same content
// at nearly the same time have the same size and ETag.
func (s *lateErrorStorage) PutWithMetadata(_ context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	content, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	if s.rivalPut != "" && key == s.rivalPut {
		if err := s.store(key, content, s.describe(content)); err != nil {
			return err
		}
	}
	described := s.describe(content)
	metadata.Size, metadata.LastModified, metadata.ETag = described.Size, described.LastModified, described.ETag
	if (s.refusePut != "" && key == s.refusePut) || (s.rivalPut != "" && key == s.rivalPut) {
		return errNotRecorded
	}
	if err := s.store(key, content, described); err != nil {
		return err
	}
	if s.latePut != "" && key == s.latePut {
		if s.afterPut != nil {
			s.afterPut()
		}
		return errNotRecorded
	}
	return nil
}

// describe returns the metadata of one more put of content.
func (s *lateErrorStorage) describe(content []byte) common.Metadata {
	s.puts++
	size := int64(len(content))
	return common.Metadata{Size: size, LastModified: time.Unix(1, s.puts), ETag: "1-" + strconv.FormatInt(size, 10)}
}

func (s *lateErrorStorage) store(key string, content []byte, metadata common.Metadata) error {
	if s.stored == nil {
		s.stored = make(map[string]common.Metadata)
	}
	s.stored[key] = metadata
	return s.mockStorage.Put(key, bytes.NewReader(content))
}

func (s *lateErrorStorage) Delete(key string) error {
	if run := s.beforeDelete; run != nil {
		s.beforeDelete = nil
		run()
	}
	if s.refuseDelete != "" && key == s.refuseDelete {
		s.runAfterDelete()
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
		s.runAfterDelete()
		return errNotRecorded
	}
	return nil
}

// runAfterDelete runs afterDelete when it has not run yet.
func (s *lateErrorStorage) runAfterDelete() {
	if run := s.afterDelete; run != nil {
		s.afterDelete = nil
		run()
	}
}

// GetMetadata returns what the last put gave the object.
func (s *lateErrorStorage) GetMetadata(_ context.Context, key string) (*common.Metadata, error) {
	metadata, ok := s.stored[key]
	s.runAfterLookup()
	if !ok {
		return nil, common.ErrMetadataNotFound
	}
	return &metadata, nil
}

// runAfterLookup runs afterLookup when it has not run yet.
func (s *lateErrorStorage) runAfterLookup() {
	if run := s.afterLookup; run != nil {
		s.afterLookup = nil
		run()
	}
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

// createOldAgain stores an object of another writer, with its metadata, under
// renameOld.
func createOldAgain(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
	t.Helper()
	if err := storage.mockStorage.Put(dataKey(renameOld), strings.NewReader(recreatedContent)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	meta := fileMetadata{Name: renameOld, Size: int64(len(recreatedContent)), Mode: 0o777}
	if err := sfs.putMetadataInternal(renameOld, meta); err != nil {
		t.Fatalf("metadata of the old name: %v", err)
	}
}

// requireOldCreatedAgain checks that renameOld has the object and the metadata of
// createOldAgain.
func requireOldCreatedAgain(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
	t.Helper()
	if got := storedBytes(t, storage, dataKey(renameOld)); got != recreatedContent {
		t.Errorf("old object = %q, want %q", got, recreatedContent)
	}
	requireKeys(t, storage, map[string]bool{metadataPrefix + renameOld: true})
	info, err := sfs.Stat(renameOld)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Size() != int64(len(recreatedContent)) || info.Mode().Perm() != 0o777 {
		t.Errorf("old name = %d bytes, mode %s, want the metadata of the other writer", info.Size(), info.Mode())
	}
}

// A delete that was made and returned an error leaves the new name as the only
// copy, so the rename keeps it. It writes no metadata there, because another writer
// can own that name by now. The old metadata stays, and the error says so.
func TestRenameKeepsNewObjectWhenOldIsGone(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		storage.lateDelete = true
		err := sfs.Rename(renameOld, renameNew)
		if !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		for _, want := range []string{"the new name may hold it without its metadata", "the metadata of the old name stays"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Rename = %q, want it to say %q", err, want)
			}
		}
		requireKeys(t, storage, map[string]bool{
			dataKey(renameOld):         false,
			dataKey(renameNew):         true,
			metadataPrefix + renameOld: true,
			metadataPrefix + renameNew: false,
		})
	})
}

// Another writer creates the old name again right after a delete that was made and
// returned an error. The metadata of that writer stays.
func TestRenameLeavesMetadataOfNextWriterOfOldName(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		storage.lateDelete = true
		storage.afterDelete = func() { createOldAgain(t, sfs, storage, dataKey) }
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		requireOldCreatedAgain(t, sfs, storage, dataKey)
	})
}

// A delete that changed nothing leaves the object under both names. The metadata
// stays with the old name, because another writer can own the new one by now, and
// the error says what is left. The same rename then finishes.
func TestRenameKeepsBothWhenOldStays(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		if err := sfs.Chmod(renameOld, 0o600); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		mode := modeOf(t, sfs, renameOld)
		storage.refuseDelete = dataKey(renameOld)
		err := sfs.Rename(renameOld, renameNew)
		if !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		if !strings.Contains(err.Error(), "the new name may hold it without its metadata") {
			t.Errorf("Rename = %q, want it to say what the new name may hold", err)
		}
		requireUnclaimed(t, sfs, storage, dataKey, false)
		if got := modeOf(t, sfs, renameOld); got != mode {
			t.Errorf("mode of the old name = %s, want %s", got, mode)
		}

		storage.refuseDelete = ""
		if err := sfs.Rename(renameOld, renameNew); err != nil {
			t.Fatalf("second Rename: %v", err)
		}
		requireMoved(t, sfs, storage, dataKey, mode)
	})
}

// Another writer replaces the new object and its metadata after the copy, and the
// delete of the old object returns an error, whether it was made or not. The object
// and the metadata of that writer stay.
func TestRenameLeavesMetadataOfWriterWhenDeleteFails(t *testing.T) {
	for name, oldStays := range map[string]bool{"old stays": true, "old is gone": false} {
		t.Run(name, func(t *testing.T) {
			eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
				if oldStays {
					storage.refuseDelete = dataKey(renameOld)
				} else {
					storage.lateDelete = true
				}
				storage.beforeDelete = func() {
					putOwned(t, sfs, dataKey(renameNew), recreatedContent, 0o777)
				}
				if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
					t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
				}
				requireKeys(t, storage, map[string]bool{
					dataKey(renameOld):         oldStays,
					metadataPrefix + renameOld: true,
				})
				if got := storedBytes(t, storage, dataKey(renameNew)); got != recreatedContent {
					t.Errorf("new object = %q, want %q", got, recreatedContent)
				}
				info, err := sfs.Stat(renameNew)
				if err != nil {
					t.Fatalf("Stat: %v", err)
				}
				if info.Size() != int64(len(recreatedContent)) || info.Mode().Perm() != 0o777 {
					t.Errorf("new name = %d bytes, mode %s, want the metadata of the other writer", info.Size(), info.Mode())
				}
			})
		})
	}
}

// Another writer creates the old name again after the delete was made. The copy
// under the new name is then the only one of the renamed object, and it stays.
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

// A metadata write that returned an error leaves the metadata of the old name,
// whether it was made or not, and the error says so. The object has only the new
// name by then.
func TestRenameKeepsOldMetadataWhenMetadataWriteFails(t *testing.T) {
	for name, made := range map[string]bool{"write made": true, "write not made": false} {
		t.Run(name, func(t *testing.T) {
			eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
				mode := modeOf(t, sfs, renameOld)
				if made {
					storage.latePut = metadataPrefix + renameNew
				} else {
					storage.refusePut = metadataPrefix + renameNew
				}
				err := sfs.Rename(renameOld, renameNew)
				if !errors.Is(err, errNotRecorded) {
					t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
				}
				for _, want := range []string{"the new name holds the object and may hold its metadata", "the metadata of the old name stays"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("Rename = %q, want it to say %q", err, want)
					}
				}
				requireKeys(t, storage, map[string]bool{
					dataKey(renameOld):         false,
					dataKey(renameNew):         true,
					metadataPrefix + renameOld: true,
					metadataPrefix + renameNew: made,
				})
				if got := modeOf(t, sfs, renameOld); got != mode {
					t.Errorf("mode of the old name = %s, want %s", got, mode)
				}
			})
		})
	}
}

// Another writer creates the old name again after the delete, and the metadata
// write of the rename is made and returns an error. The object and the metadata of
// that writer stay.
func TestRenameLeavesMetadataOfNextWriterWhenMetadataWriteReportsLate(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		storage.latePut = metadataPrefix + renameNew
		storage.afterPut = func() { createOldAgain(t, sfs, storage, dataKey) }
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		requireOldCreatedAgain(t, sfs, storage, dataKey)
	})
}

// putOwned stores an object with its metadata under renameNew.
func putOwned(t *testing.T, sfs *StorageFS, dataKey, content string, mode os.FileMode) {
	t.Helper()
	if err := sfs.storage.Put(dataKey, strings.NewReader(content)); err != nil {
		t.Fatalf("Put(%q): %v", dataKey, err)
	}
	if err := sfs.putMetadataInternal(renameNew, fileMetadata{Name: renameNew, Size: int64(len(content)), Mode: mode}); err != nil {
		t.Fatalf("metadata of %q: %v", renameNew, err)
	}
}

// A write that was made and returned an error leaves the object under both
// names. The metadata of the new name stays as it was, because another writer
// can own that name by now, and the error says that the copy can be there. The
// same rename then finishes.
func TestRenameLeavesMetadataWhenPutReportsLate(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run("with metadata "+strconv.FormatBool(owned), func(t *testing.T) {
			eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
				if err := sfs.Chmod(renameOld, 0o600); err != nil {
					t.Fatalf("Chmod: %v", err)
				}
				mode := modeOf(t, sfs, renameOld)
				if owned {
					putOwned(t, sfs, dataKey(renameNew), recreatedContent, 0o777)
				}
				storage.latePut = dataKey(renameNew)
				err := sfs.Rename(renameOld, renameNew)
				if !errors.Is(err, errNotRecorded) {
					t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
				}
				if !strings.Contains(err.Error(), "the new name may hold the copy") {
					t.Errorf("Rename = %q, want it to say that the new name may hold the copy", err)
				}
				requireUnclaimed(t, sfs, storage, dataKey, owned)
				if got := modeOf(t, sfs, renameOld); got != mode {
					t.Errorf("mode of the old name = %s, want %s", got, mode)
				}

				storage.latePut = ""
				if err := sfs.Rename(renameOld, renameNew); err != nil {
					t.Fatalf("second Rename: %v", err)
				}
				requireMoved(t, sfs, storage, dataKey, mode)
			})
		})
	}
}

// Another writer replaces the new object and its metadata after the write of
// the rename returned its error. A lookup that the rename makes before that
// still finds the copy, so it must not lead to a write of metadata.
func TestRenameLeavesMetadataOfLaterWriter(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		storage.latePut = dataKey(renameNew)
		storage.afterLookup = func() {
			storage.latePut = ""
			putOwned(t, sfs, dataKey(renameNew), recreatedContent, 0o777)
		}
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		storage.runAfterLookup() // a rename without a lookup ends before the other writer
		if got := storedBytes(t, storage, dataKey(renameNew)); got != recreatedContent {
			t.Errorf("new object = %q, want %q", got, recreatedContent)
		}
		requireUnclaimed(t, sfs, storage, dataKey, true)
	})
}

// A write that changed nothing leaves both names as they were, also when the
// new name already has the same content.
func TestRenameKeepsOwnerWhenPutFails(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		oldMode := modeOf(t, sfs, renameOld)
		content := storedBytes(t, storage, dataKey(renameOld))
		putOwned(t, sfs, dataKey(renameNew), content, 0o777)
		storage.refusePut = dataKey(renameNew)
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		if got := modeOf(t, sfs, renameOld); got != oldMode {
			t.Errorf("mode of the old name = %s, want %s", got, oldMode)
		}
		if got, want := modeOf(t, sfs, renameNew), os.FileMode(0o777).String(); got != want {
			t.Errorf("mode of the new name = %s, want %s", got, want)
		}
	})
}

// A write that fails on a new name leaves no metadata there.
func TestRenameLeavesNoMetadataWhenPutFails(t *testing.T) {
	eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
		storage.refusePut = dataKey(renameNew)
		if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
			t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
		}
		requireKeys(t, storage, map[string]bool{
			dataKey(renameOld):         true,
			dataKey(renameNew):         false,
			metadataPrefix + renameOld: true,
			metadataPrefix + renameNew: false,
		})
	})
}

// Another writer stores the same content under the new name while the write of
// the rename fails. The new name is then the object of that writer, and it keeps
// the metadata that the writer gave it, or has none yet.
func TestRenameLeavesMetadataOfOtherWriter(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run("with metadata "+strconv.FormatBool(owned), func(t *testing.T) {
			eachRename(t, func(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string) {
				if owned {
					putOwned(t, sfs, dataKey(renameNew), storedBytes(t, storage, dataKey(renameOld)), 0o777)
				}
				storage.rivalPut = dataKey(renameNew)
				if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
					t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
				}
				requireUnclaimed(t, sfs, storage, dataKey, owned)
			})
		})
	}
}

// requireUnclaimed checks that a rename left both objects and the old metadata,
// and did not write the metadata of the new name. owned says whether putOwned
// gave the new name metadata with mode 0777.
func requireUnclaimed(t *testing.T, sfs *StorageFS, storage *lateErrorStorage, dataKey func(string) string, owned bool) {
	t.Helper()
	requireKeys(t, storage, map[string]bool{
		dataKey(renameOld):         true,
		dataKey(renameNew):         true,
		metadataPrefix + renameOld: true,
		metadataPrefix + renameNew: owned,
	})
	if !owned {
		return
	}
	if got, want := modeOf(t, sfs, renameNew), os.FileMode(0o777).String(); got != want {
		t.Errorf("mode of the new name = %s, want %s", got, want)
	}
}
