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

//go:build unix

package local

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// replacingStore calls opened, with the name, when it has opened an object and
// nothing was read from it yet.
type replacingStore struct {
	*Local
	opened func(name string)
}

func (s replacingStore) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	reader, err := s.Local.GetWithContext(ctx, key)
	if err == nil {
		s.opened(key)
	}
	return reader, err
}

// deafStore is a replacingStore that does not hand on the context of a read.
type deafStore struct{ replacingStore }

func (s deafStore) GetWithContext(_ context.Context, key string) (io.ReadCloser, error) {
	return s.replacingStore.GetWithContext(context.Background(), key)
}

// TestArchive_CopyReplacedDuringTheReadBack: another writer changes the copy, or
// the record of its key, while the archive reads the old file. What was verified
// is not at the destination any more, so the object stays.
func TestArchive_CopyReplacedDuringTheReadBack(t *testing.T) {
	put := func(t *testing.T, store *Local, name string) {
		if err := store.Put(name, strings.NewReader("other")); err != nil {
			t.Error(err)
		}
	}
	for name, tc := range map[string]struct {
		key     string
		custom  map[string]string
		record  bool
		replace func(t *testing.T, store *Local, name string)
	}{
		"object": {key: "logs/a", replace: put},
		"metadata": {key: "logs/a", replace: func(t *testing.T, store *Local, name string) {
			if err := store.UpdateMetadata(t.Context(), name, &common.Metadata{ContentType: "text/other"}); err != nil {
				t.Error(err)
			}
		}},
		"deleted": {key: "logs/a", replace: func(t *testing.T, store *Local, name string) {
			if err := store.Delete(name); err != nil {
				t.Error(err)
			}
		}},
		"record of the key": {
			key:     "logs/A", // its name does not tell it, and the metadata has no room
			custom:  map[string]string{"a": strings.Repeat("a", 1020), "b": strings.Repeat("b", 1020)},
			record:  true,
			replace: put,
		},
	} {
		for wrapper, wrap := range map[string]func(replacingStore) common.Archiver{
			"known":             func(s replacingStore) common.Archiver { return s },
			"known, no context": func(s replacingStore) common.Archiver { return deafStore{s} },
			"hidden":            func(s replacingStore) common.Archiver { return silentStore{s} },
			"hidden, no context": func(s replacingStore) common.Archiver {
				return silentStore{deafStore{s}}
			},
		} {
			if tc.record && wrapper == "hidden, no context" {
				continue // nothing tells where its record is
			}
			t.Run(name+", "+wrapper, func(t *testing.T) {
				l, inner := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
				if err := l.PutWithMetadata(t.Context(), tc.key, strings.NewReader("old"), &common.Metadata{Custom: tc.custom}); err != nil {
					t.Fatal(err)
				}
				id, err := l.archiveID()
				if err != nil {
					t.Fatal(err)
				}
				replaced := false
				destination := wrap(replacingStore{inner, func(name string) {
					if !replaced && (name == keyRecordName(id, tc.key)) == tc.record {
						replaced = true
						tc.replace(t, inner, name)
					}
				}})
				err = l.ArchiveIfUnmodified(t.Context(), tc.key, ageOf(t, l, tc.key), destination)
				if !errors.Is(err, errArchiveNotVerified) {
					t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotVerified", err)
				}
				if !replaced {
					t.Error("nothing was replaced")
				}
				requireSource(t, l, tc.key, true)
			})
		}
	}
}

// TestArchive_WritersOfTheCopyWaitForTheRemoval: from the last look at the copy
// until the source is removed no other store on the directory can take the lock
// to replace the copy.
func TestArchive_WritersOfTheCopyWaitForTheRemoval(t *testing.T) {
	const key = "logs/a"
	l, stores := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 2)
	putOldObject(t, l, key)
	name, err := l.archiveName(key)
	if err != nil {
		t.Fatal(err)
	}
	err = l.archiveRevision(t.Context(), key, ageOf(t, l, key), stores[0], func(remove func() error) error {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		release, err := stores[1].lockToPublish(ctx, name)
		if err == nil {
			release()
			t.Error("a writer got the lock of the copy before the source was removed")
		}
		return remove()
	})
	if err != nil {
		t.Fatal(err)
	}
	requireSource(t, l, key, false)
	release, err := stores[1].lockToPublish(t.Context(), name)
	if err != nil {
		t.Fatalf("the lock of the copy is still held: %v", err)
	}
	release()
}

// TestArchive_DestinationLockBusy: a destination whose store lock another store
// keeps, as one does that archives the other way, ends the archive within the
// bound. The object stays, and the next archive removes it.
func TestArchive_DestinationLockBusy(t *testing.T) {
	const key = "logs/a"
	old := copyLockWait
	copyLockWait = 30 * time.Millisecond
	t.Cleanup(func() { copyLockWait = old })
	l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, key)
	var release func()
	busy := replacingStore{destination, func(string) {
		if release == nil {
			var err error
			if release, err = destination.lockStore(t.Context(), true); err != nil {
				t.Error(err)
			}
		}
	}}
	start := time.Now()
	err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), busy)
	if !errors.Is(err, errArchiveNotVerified) || errors.Is(err, common.ErrUnavailable) {
		t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotVerified alone", err)
	}
	if took := time.Since(start); took > storeLockWait/2 {
		t.Errorf("the archive took %v", took)
	}
	requireSource(t, l, key, true)
	if release == nil {
		t.Fatal("the destination was not read")
	}
	release()
	if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), busy); err != nil {
		t.Fatal(err)
	}
	requireSource(t, l, key, false)
}
