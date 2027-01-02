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
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// changingStore is a metadataStore that changes the metadata it stores.
type changingStore struct {
	metadataStore
	change func(*common.Metadata)
}

func (c *changingStore) PutWithMetadata(ctx context.Context, key string, r io.Reader, metadata *common.Metadata) error {
	changed := *metadata
	c.change(&changed)
	return c.metadataStore.PutWithMetadata(ctx, key, r, &changed)
}

// TestArchive_ContentHeadersVerified: the source is removed only when the
// destination gives back the content type and the content encoding it was sent.
func TestArchive_ContentHeadersVerified(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		change func(*common.Metadata)
		kept   bool
	}{
		"no content type":      {func(m *common.Metadata) { m.ContentType = "" }, true},
		"other content type":   {func(m *common.Metadata) { m.ContentType = "application/octet-stream" }, true},
		"no content encoding":  {func(m *common.Metadata) { m.ContentEncoding = "" }, true},
		"both headers as sent": {func(*common.Metadata) {}, false},
	} {
		t.Run(name, func(t *testing.T) {
			l, destination := openStores(t, t.TempDir(), 1)[0], &changingStore{change: tc.change}
			putOldWith(t, l, l, key, &common.Metadata{ContentType: "text/plain", ContentEncoding: "gzip"})

			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
			if tc.kept != errors.Is(err, errArchiveNotVerified) || (!tc.kept && err != nil) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotVerified: %v", err, tc.kept)
			}
			requireSource(t, l, key, tc.kept)
			if !tc.kept {
				return
			}
			mustAddPolicy(t, l, archivePolicy(destination))
			l.processLifecycle(t.Context())
			requireSource(t, l, key, true)
		})
	}
}

// TestArchive_WrappedDestinationIsTheStore: an encrypted wrapper does not hide
// that the destination is the store itself.
func TestArchive_WrappedDestinationIsTheStore(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		store int // 0 is the store itself, 1 another one on its directory
		depth int
	}{
		"same Local":                    {0, 1},
		"same Local, wrapped twice":     {0, 2},
		"same directory":                {1, 1},
		"same directory, wrapped twice": {1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			stores := openStores(t, t.TempDir(), 2)
			l := stores[0]
			var destination common.Storage = stores[tc.store]
			for range tc.depth {
				destination = common.NewEncryptedStorage(destination, rotatedFactory("first"))
			}
			putOldObject(t, l, key)

			if err := l.Archive(key, destination); !errors.Is(err, errArchiveToSelf) {
				t.Errorf("Archive() = %v, want errArchiveToSelf", err)
			}
			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errArchiveToSelf) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveToSelf", err)
			}
			mustAddPolicy(t, l, archivePolicy(destination))
			l.processLifecycle(t.Context())
			requireSource(t, l, key, true)
			if keys, err := l.List(""); err != nil || !slices.Equal(keys, []string{key}) {
				t.Errorf("List() = %v, %v; want only %s", keys, err, key)
			}
		})
	}

	t.Run("another directory", func(t *testing.T) {
		l, other := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
		destination := common.NewEncryptedStorage(other, rotatedFactory("first"))
		putOldObject(t, l, key)
		mustAddPolicy(t, l, archivePolicy(destination))
		l.processLifecycle(t.Context())
		requireSource(t, l, key, false)
		wantPlain(t, destination, passCopyName(t, l, key), oldBody)
	})
}
