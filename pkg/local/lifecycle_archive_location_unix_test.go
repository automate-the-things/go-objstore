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
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// silentStore is a storage that does not tell what it forwards to.
type silentStore struct{ common.Storage }

// storeBelow returns a store, a destination whose directory is the parent of
// that of the store, and the archive ID of the store.
func storeBelow(t *testing.T) (l, destination *Local, id string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "store")
	if err := os.Mkdir(path, 0750); err != nil {
		t.Fatal(err)
	}
	l, destination = openStores(t, path, 1)[0], openStores(t, dir, 1)[0]
	id, err := l.archiveID()
	if err != nil {
		t.Fatal(err)
	}
	return l, destination, id
}

// linkInto makes name, below the directory of destination, a relative link to
// target below the same directory.
func linkInto(t *testing.T, destination *Local, name, target string) {
	t.Helper()
	path := filepath.Join(destination.path, name)
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(filepath.Dir(path), filepath.Join(destination.path, target))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(relative, path); err != nil {
		t.Fatal(err)
	}
}

// wantFile checks that name below the directory of l is a file, and no link.
func wantFile(t *testing.T, l *Local, name string) {
	t.Helper()
	info, err := os.Lstat(filepath.Join(l.path, name))
	if err != nil {
		t.Error(err)
		return
	}
	if !info.Mode().IsRegular() {
		t.Errorf("%s has mode %v, want a file", name, info.Mode())
	}
}

// TestArchive_LinkInDestinationLeadsIntoTheStore: the destination is a directory
// above the store, and a link in it leads the copy into the store. Nothing is
// copied, and the object stays.
func TestArchive_LinkInDestinationLeadsIntoTheStore(t *testing.T) {
	const key = "logs/a"
	for name, wrap := range map[string]func(*Local) common.Storage{
		"plain":     func(inner *Local) common.Storage { return inner },
		"encrypted": func(inner *Local) common.Storage { return common.NewEncryptedStorage(inner, rotatedFactory("first")) },
		"hidden":    func(inner *Local) common.Storage { return silentStore{inner} },
	} {
		for place, target := range map[string]string{"below the store": "store/archive", "the store": "store"} {
			t.Run(name+" to "+place, func(t *testing.T) {
				l, inner, id := storeBelow(t)
				if err := os.MkdirAll(filepath.Join(inner.path, target), 0750); err != nil {
					t.Fatal(err)
				}
				linkInto(t, inner, id, target)
				linkInto(t, inner, "logs", "store/logs")
				destination := wrap(inner)
				putOldObject(t, l, key)

				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errCopyInStore) {
					t.Errorf("ArchiveIfUnmodified() = %v, want errCopyInStore", err)
				}
				if err := l.Archive(key, destination); err == nil {
					t.Error("Archive() over the object itself = nil, want an error")
				}
				mustAddPolicy(t, l, archivePolicy(destination))
				l.processLifecycle(t.Context())
				requireSource(t, l, key, true)
				keys, err := l.List("")
				if err != nil || len(keys) != 1 {
					t.Errorf("List() = %v, %v; want only %s", keys, err, key)
				}
			})
		}
	}
}

// TestArchive_DestinationDirectoryMovedIntoTheStore: the directory of the copy
// is moved into the store while the copy is written.
func TestArchive_DestinationDirectoryMovedIntoTheStore(t *testing.T) {
	const key = "logs/a"
	l, destination, id := storeBelow(t)
	putOldObject(t, l, key)
	destination.afterStage = func(string) {
		if err := os.Rename(filepath.Join(destination.path, id), filepath.Join(l.path, "moved")); err != nil {
			t.Error(err)
		}
		linkInto(t, destination, id, "store/moved")
	}
	if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errCopyInStore) {
		t.Errorf("ArchiveIfUnmodified() = %v, want errCopyInStore", err)
	}
	requireSource(t, l, key, true)
}

// closingStore is a storage that does not tell what it forwards to, and calls
// closed when a reader of it is closed.
type closingStore struct {
	silentStore
	closed func()
}

type closingReader struct {
	io.ReadCloser
	closed func()
}

func (r closingReader) Close() error {
	defer r.closed()
	return r.ReadCloser.Close()
}

func (s closingStore) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	reader, err := s.silentStore.GetWithContext(ctx, key)
	if err != nil {
		return nil, err
	}
	return closingReader{reader, s.closed}, nil
}

// TestArchive_DestinationDirectoryMovedAfterTheReadBack: the directory of the
// copy is moved into the store after the copy was read back and before the object
// is removed. The object stays.
func TestArchive_DestinationDirectoryMovedAfterTheReadBack(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		hidden, link bool
		want         error
	}{
		"link in its place":                    {link: true, want: errCopyInStore},
		"nothing in its place":                 {want: errArchiveNotVerified},
		"link in its place, hidden by wrapper": {hidden: true, link: true, want: errCopyInStore},
	} {
		t.Run(name, func(t *testing.T) {
			l, inner, id := storeBelow(t)
			putOldObject(t, l, key)
			moved := false
			move := func() {
				if moved {
					return
				}
				moved = true
				if err := os.Rename(filepath.Join(inner.path, id), filepath.Join(l.path, "moved")); err != nil {
					t.Error(err)
				}
				if tc.link {
					linkInto(t, inner, id, "store/moved")
				}
			}
			var destination common.Archiver = inner
			allowed := func(remove func() error) error { move(); return remove() }
			if tc.hidden {
				destination = closingStore{silentStore{inner}, move}
				allowed = func(remove func() error) error { return remove() }
			}
			if err := l.archiveRevision(t.Context(), key, ageOf(t, l, key), destination, allowed); !errors.Is(err, tc.want) {
				t.Errorf("archiveRevision() = %v, want %v", err, tc.want)
			}
			if !moved {
				t.Error("the directory was not moved")
			}
			requireSource(t, l, key, true)
		})
	}
}

// TestArchive_ReusedCopyIsALinkIntoTheStore: the copy that seems to be there
// already is a link to the object, or its metadata is a link to that of the
// object. The object is copied before it is removed.
func TestArchive_ReusedCopyIsALinkIntoTheStore(t *testing.T) {
	const key = "logs/a"
	for name, linked := range map[string][]string{
		"object and metadata": {"", metadataSuffix},
		"metadata":            {metadataSuffix},
	} {
		t.Run(name, func(t *testing.T) {
			l, destination, id := storeBelow(t)
			putOldObject(t, l, key)
			content, err := os.ReadFile(filepath.Join(l.path, key))
			if err != nil {
				t.Fatal(err)
			}
			second := nameByDigest(id, key)
			if len(linked) == 1 {
				if err := destination.Put(second, strings.NewReader(string(content))); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(destination.path, second+metadataSuffix)); err != nil {
					t.Fatal(err)
				}
			}
			for _, suffix := range linked {
				linkInto(t, destination, second+suffix, "store/"+key+suffix)
			}

			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
				t.Fatal(err)
			}
			requireSource(t, l, key, false)
			wantFile(t, destination, second)
			wantFile(t, destination, second+metadataSuffix)
			wantContent(t, destination, second, string(content))
		})
	}
}

// TestArchive_KeyRecordIsALinkIntoTheStore: the record of the key of a copy is
// a link to an object in the store. A record of its own replaces it.
func TestArchive_KeyRecordIsALinkIntoTheStore(t *testing.T) {
	const key = "logs/A" // its name does not tell it, and the metadata has no room
	l, destination, id := storeBelow(t)
	custom := map[string]string{"a": strings.Repeat("a", 1020), "b": strings.Repeat("b", 1020)}
	if err := l.PutWithMetadata(t.Context(), key, strings.NewReader("x"), &common.Metadata{Custom: custom}); err != nil {
		t.Fatal(err)
	}
	if err := l.Put("record", strings.NewReader(key)); err != nil {
		t.Fatal(err)
	}
	record := keyRecordName(id, key)
	linkInto(t, destination, record, "store/record")

	if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
		t.Fatal(err)
	}
	requireSource(t, l, key, false)
	wantFile(t, destination, record)
	wantContent(t, destination, record, key)
}

// TestLifecycle_LinkIntoTheStoreKeepsOneObject: a link that leads one copy into
// the store does not keep the pass from the other objects.
func TestLifecycle_LinkIntoTheStoreKeepsOneObject(t *testing.T) {
	const blocked, free = "logs/a/b", "logs/c"
	l, destination, id := storeBelow(t)
	if err := os.Mkdir(filepath.Join(l.path, "archive"), 0750); err != nil {
		t.Fatal(err)
	}
	linkInto(t, destination, id+"/logs/a", "store/archive")
	for _, key := range []string{blocked, free} {
		putOldObject(t, l, key)
		ageObject(t, l, l.path, key, time.Now().Add(-48*time.Hour))
	}
	mustAddPolicy(t, l, archivePolicy(destination))
	l.processLifecycle(t.Context())
	requireSource(t, l, blocked, true)
	requireSource(t, l, free, false)
	wantFile(t, destination, id+"/"+free)
}
