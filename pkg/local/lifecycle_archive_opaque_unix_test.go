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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// renamingStore is a wrapper with names of its own. It passes on neither the
// context nor the reader it was given, so nothing in the store behind it tells
// that an archive wrote there.
type renamingStore struct {
	common.Storage
	puts int
}

func (s *renamingStore) stored(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "objects/" + hex.EncodeToString(sum[:])
}

func (s *renamingStore) PutWithMetadata(_ context.Context, key string, r io.Reader, metadata *common.Metadata) error {
	s.puts++
	return s.Storage.PutWithMetadata(context.Background(), s.stored(key), struct{ io.Reader }{r}, metadata)
}

func (s *renamingStore) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.Storage.GetWithContext(ctx, s.stored(key))
}

func (s *renamingStore) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	return s.Storage.GetMetadata(ctx, s.stored(key))
}

// TestArchive_RenamedCopyKeepsTheSource: a copy that reads back as it was sent
// does not let the source go when no store reported that it took the copy. The
// copy may be the source store's own, under a name that tells nothing.
func TestArchive_RenamedCopyKeepsTheSource(t *testing.T) {
	const key, second = "logs/a", "logs/b"
	for name, open := range map[string]func(t *testing.T, l *Local, dir string) *Local{
		"in the store itself": func(_ *testing.T, l *Local, _ string) *Local { return l },
		"in a directory of the store": func(t *testing.T, _ *Local, dir string) *Local {
			return openStores(t, filepath.Join(dir, "sub"), 1)[0]
		},
		"in another store": func(t *testing.T, _ *Local, _ string) *Local {
			return openStores(t, t.TempDir(), 1)[0]
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := openStores(t, dir, 1)[0]
			destination := &renamingStore{Storage: open(t, l, dir)}
			putOldObject(t, l, key)
			putOldObject(t, l, second)

			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
			if !errors.Is(err, errArchiveNotApart) || !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotApart and ErrNotSupported", err)
			}

			// The answer is for the destination, so a pass asks once.
			recorder := newPassRecorder()
			l.SetLogger(recorder)
			mustAddPolicy(t, l, archivePolicy(destination))
			destination.puts = 0
			passInBackground(t.Context(), t, l)()
			if destination.puts != 1 {
				t.Errorf("the pass sent %d copies, want 1", destination.puts)
			}
			if len(recorder.warnings) != 1 || recorder.warnings[0]["policy_id"] != "archive-logs" || len(recorder.errors) != 0 {
				t.Errorf("warnings %v and errors %v logged, want one warning for the policy", recorder.warnings, recorder.errors)
			}
			wantContent(t, l, key, oldBody)
			wantContent(t, l, second, oldBody)
		})
	}
}
