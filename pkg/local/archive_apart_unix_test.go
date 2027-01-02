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
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// hidingStore forwards a copy without its context and with a body of its own, so
// the store behind it cannot tell that it takes a copy. Then it calls after.
type hidingStore struct {
	common.Storage
	after func(key string) error
}

func (h *hidingStore) PutWithMetadata(_ context.Context, key string, r io.Reader, metadata *common.Metadata) error {
	err := h.Storage.PutWithMetadata(context.Background(), key, struct{ io.Reader }{r}, metadata)
	if err != nil || h.after == nil {
		return err
	}
	return h.after(key)
}

// passForwarders are the forwarders, and one that hides the copy too.
func passForwarders() map[string]func(common.Storage) common.Archiver {
	all := maps.Clone(forwarders)
	all["wrapper that hides the copy"] = func(s common.Storage) common.Archiver { return &hidingStore{Storage: s} }
	return all
}

// TestArchive_ReplacedCopyStays: an object that another writer puts in the place
// of a copy in the store itself is not removed, whether the copy reads back as
// what was sent or not.
func TestArchive_ReplacedCopyStays(t *testing.T) {
	const key = "logs/a"
	for name, body := range map[string]string{"other content": "of another writer", "same content": oldBody} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldObject(t, l, key)
			copyName := passCopyName(t, l, key)
			destination := &hidingStore{l, func(key string) error { return l.Put(key, strings.NewReader(body)) }}
			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err == nil {
				t.Error("ArchiveIfUnmodified() = nil, want an error")
			}
			requireSource(t, l, key, true)
			wantContent(t, l, copyName, body)
		})
	}
}

// TestArchive_HiddenCopyInTheStore: a wrapper that hides that it forwards to the
// store itself is not taken for another store.
func TestArchive_HiddenCopyInTheStore(t *testing.T) {
	const key = "logs/a"
	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, key)
	if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), &hidingStore{Storage: l}); !errors.Is(err, errArchiveNotApart) {
		t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotApart", err)
	}
	requireSource(t, l, key, true)
}

// TestArchive_HiddenCopyInAnotherStore: the same wrapper around a store in
// another directory does not show that it is one. The copy is there, and the
// source stays.
func TestArchive_HiddenCopyInAnotherStore(t *testing.T) {
	const key = "logs/a"
	l, other := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, key)
	err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), &hidingStore{Storage: other})
	if !errors.Is(err, errArchiveNotApart) || !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotApart and ErrNotSupported", err)
	}
	requireSource(t, l, key, true)
	wantContent(t, other, passCopyName(t, l, key), oldBody)
}

// TestArchive_ForwardedBelowTheStore: a wrapper around a store in a directory of
// the source is no other store. The source stays.
func TestArchive_ForwardedBelowTheStore(t *testing.T) {
	const key = "logs/a"
	for name, forward := range passForwarders() {
		for _, below := range []string{"sub", "sub/deep"} {
			t.Run(name+", "+below, func(t *testing.T) {
				dir := t.TempDir()
				l := openStores(t, dir, 1)[0]
				inside := openStores(t, filepath.Join(dir, below), 1)[0]
				putOldObject(t, l, key)
				destination := forward(inside)
				err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
				if !errors.Is(err, errArchiveToSelf) && !errors.Is(err, errArchiveNotApart) {
					t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveToSelf or errArchiveNotApart", err)
				}
				requireSource(t, l, key, true)
				mustAddPolicy(t, l, archivePolicy(destination))
				l.processLifecycle(t.Context())
				wantContent(t, l, key, oldBody)
			})
		}
	}
}

// TestArchive_EarlierCopyBelowTheStore: a copy that is already there, under the
// second name and in a directory of the source, does not let the source go.
func TestArchive_EarlierCopyBelowTheStore(t *testing.T) {
	const key = "logs/a"
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	inside := openStores(t, filepath.Join(dir, "sub"), 1)[0]
	putOldObject(t, l, key)
	id, _, _ := strings.Cut(passCopyName(t, l, key), "/")
	putOldBody(t, inside, id+"/logs", "copy of the key logs")
	putOldBody(t, inside, nameByDigest(id, key), oldBody)
	if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), &hidingStore{Storage: inside}); !errors.Is(err, errArchiveNotApart) {
		t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotApart", err)
	}
	requireSource(t, l, key, true)
}

// TestArchiveDirect_ForwardedBelowTheStore: a direct archive to a wrapper around
// a store in a directory of the source is refused, and nothing is written.
func TestArchiveDirect_ForwardedBelowTheStore(t *testing.T) {
	const key = "logs/a"
	for name, forward := range directForwarders() {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := openStores(t, dir, 1)[0]
			inside := openStores(t, filepath.Join(dir, "sub"), 1)[0]
			putOldObject(t, l, key)
			if err := l.Archive(key, forward(inside)); !errors.Is(err, errArchiveToSelf) {
				t.Errorf("Archive() = %v, want errArchiveToSelf", err)
			}
			wantKeys(t, inside)
			wantContent(t, l, key, oldBody)
		})
	}
}

// overtakenArchiver forwards only Put, and a user's put of the same key ends
// just before it.
type overtakenArchiver struct {
	store *Local
	body  string
}

func (o *overtakenArchiver) Put(key string, r io.Reader) error {
	if err := o.store.Put(key, strings.NewReader(o.body)); err != nil {
		return err
	}
	return o.store.Put(key, r)
}

// TestArchiveDirect_KeepsAPutDuringTheCopy: a direct archive that a wrapper sends
// back to the store does not replace what was put after the archive opened the
// object.
func TestArchiveDirect_KeepsAPutDuringTheCopy(t *testing.T) {
	const key, newer = "logs/a", "newer"
	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, key)
	if err := l.Archive(key, &overtakenArchiver{l, newer}); !errors.Is(err, errArchiveToSelf) {
		t.Errorf("Archive() = %v, want errArchiveToSelf", err)
	}
	wantContent(t, l, key, newer)
}
