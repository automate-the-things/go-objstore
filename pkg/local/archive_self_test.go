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
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// forwardingStore is an application's wrapper: it forwards every call and does
// not tell to which store.
type forwardingStore struct{ common.Storage }

// forwardingArchiver forwards only what an archive cannot do without.
type forwardingArchiver struct{ store common.Storage }

func (f *forwardingArchiver) Put(key string, r io.Reader) error { return f.store.Put(key, r) }

func (f *forwardingArchiver) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	return f.store.GetWithContext(ctx, key)
}

// forwarders are the ways a test hides the store behind a destination.
var forwarders = map[string]func(common.Storage) common.Archiver{
	"wrapper": func(s common.Storage) common.Archiver { return &forwardingStore{s} },
	"wrapper around a wrapper": func(s common.Storage) common.Archiver {
		return &forwardingStore{&forwardingStore{s}}
	},
	"wrapper around an encrypted store": func(s common.Storage) common.Archiver {
		return &forwardingStore{common.NewEncryptedStorage(s, rotatedFactory("first"))}
	},
	"encrypted wrapper around a wrapper": func(s common.Storage) common.Archiver {
		return common.NewEncryptedStorage(&forwardingStore{s}, rotatedFactory("first"))
	},
	"wrapper without metadata": func(s common.Storage) common.Archiver { return &forwardingArchiver{s} },
}

// wantKeys checks the keys of l, in order.
func wantKeys(t *testing.T, l *Local, want ...string) {
	t.Helper()
	keys, err := l.List("")
	slices.Sort(keys)
	slices.Sort(want)
	if err != nil || !slices.Equal(keys, want) {
		t.Errorf("List() = %q, %v; want %q", keys, err, want)
	}
}

// TestArchive_ForwardedToTheStoreItself: an archive to a wrapper that forwards
// to the store itself removes nothing and leaves no copy in the store.
func TestArchive_ForwardedToTheStoreItself(t *testing.T) {
	const key = "logs/a"
	for name, forward := range forwarders {
		for of, n := range map[string]int{"same Local": 0, "same directory": 1} {
			t.Run(name+", "+of, func(t *testing.T) {
				stores := openStores(t, t.TempDir(), 2)
				l, destination := stores[0], forward(stores[n])
				putOldObject(t, l, key)
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errArchiveToSelf) {
					t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveToSelf", err)
				}
				wantKeys(t, l, key)
				mustAddPolicy(t, l, archivePolicy(destination))
				l.processLifecycle(t.Context())
				wantKeys(t, l, key)
				wantContent(t, l, key, oldBody)
			})
		}
	}
}

// TestArchive_ForwardedToAnotherStore: a wrapper around a second store is an
// archive destination like that store.
func TestArchive_ForwardedToAnotherStore(t *testing.T) {
	const key = "logs/a"
	for name, forward := range forwarders {
		t.Run(name, func(t *testing.T) {
			l, other := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
			putOldObject(t, l, key)
			mustAddPolicy(t, l, archivePolicy(forward(other)))
			l.processLifecycle(t.Context())
			wantKeys(t, l)
			wantKeys(t, other, passCopyName(t, l, key))
		})
	}
}

// TestArchive_StoreHasAnObjectWithTheNameOfTheCopy: an object that was in the
// store before under the name of the copy is not replaced, and it only keeps the
// source in the store when the destination has all the store has.
func TestArchive_StoreHasAnObjectWithTheNameOfTheCopy(t *testing.T) {
	const key, own = "logs/a", "of the user"
	for name, tc := range map[string]struct {
		self, copied bool // where the wrapper forwards to, and whether that has a copy already
		want         error
	}{
		"the store itself":          {self: true, want: errArchiveNotApart},
		"another store":             {},
		"another store with a copy": {copied: true},
	} {
		t.Run(name, func(t *testing.T) {
			l, other := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
			copyName := passCopyName(t, l, key)
			putOldBody(t, l, copyName, own)
			putOldObject(t, l, key)
			if tc.copied {
				putOldBody(t, other, copyName, "earlier copy")
			}
			if tc.self {
				other = l
			}
			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), &forwardingStore{other})
			if !errors.Is(err, tc.want) {
				t.Errorf("ArchiveIfUnmodified() = %v, want %v", err, tc.want)
			}
			requireSource(t, l, key, tc.self)
			wantContent(t, l, copyName, own)
			if !tc.self {
				wantContent(t, other, copyName, oldBody)
			}
		})
	}
}

// writingArchiver is another store. While it takes a copy, a user of the source
// writes an object with the name of the copy to the source.
type writingArchiver struct {
	forwardingStore
	source *Local
	body   string
}

func (w *writingArchiver) PutWithMetadata(ctx context.Context, key string, r io.Reader, metadata *common.Metadata) error {
	if err := w.source.Put(key, strings.NewReader(w.body)); err != nil {
		return err
	}
	return w.forwardingStore.PutWithMetadata(ctx, key, r, metadata)
}

// TestArchive_KeepsWhatItDidNotWrite: an object that appears in the store under
// the name of the copy, and is not the copy, stays, and so does the source.
func TestArchive_KeepsWhatItDidNotWrite(t *testing.T) {
	const key, own = "logs/a", "of the user"
	l, other := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, key)
	destination := &writingArchiver{forwardingStore{other}, l, own}
	if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errArchiveNotApart) {
		t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotApart", err)
	}
	requireSource(t, l, key, true)
	wantContent(t, l, passCopyName(t, l, key), own)
}

// cancelingArchiver forwards, and ends the context once it has the copy.
type cancelingArchiver struct {
	forwardingStore
	cancel context.CancelFunc
}

func (c *cancelingArchiver) PutWithMetadata(ctx context.Context, key string, r io.Reader, metadata *common.Metadata) error {
	defer c.cancel()
	return c.forwardingStore.PutWithMetadata(ctx, key, r, metadata)
}

// TestArchive_CanceledCopyToItselfIsTakenBack: a pass that is stopped after the
// copy reached the store itself leaves only the source there.
func TestArchive_CanceledCopyToItselfIsTakenBack(t *testing.T) {
	const key = "logs/a"
	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, key)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := l.ArchiveIfUnmodified(ctx, key, ageOf(t, l, key), &cancelingArchiver{forwardingStore{l}, cancel}); err == nil {
		t.Error("ArchiveIfUnmodified() = nil, want an error")
	}
	wantKeys(t, l, key)
}

// TestArchive_RemoteDestination: a backend that is no local store takes the
// objects, also when the store has an object with the name of the copy.
func TestArchive_RemoteDestination(t *testing.T) {
	const key = "logs/a"
	for name, destination := range map[string]common.Storage{
		"memory":            memory.New(),
		"memory, encrypted": common.NewEncryptedStorage(memory.New(), rotatedFactory("first")),
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			copyName := passCopyName(t, l, key)
			for range 2 {
				putOldObject(t, l, key)
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
					t.Fatal(err)
				}
				requireSource(t, l, key, false)
				wantPlain(t, destination, copyName, oldBody)
				putOldBody(t, l, copyName, "of the user")
			}
			wantKeys(t, l, copyName)
		})
	}
}
