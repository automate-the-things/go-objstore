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
	"errors"
	"os"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLocal_FailedUnlinkKeepsMetadata: an object whose data file cannot be
// removed keeps its metadata, and the archive that is tried again gives the
// destination that metadata once more. The object goes when the unlink works.
func TestLocal_FailedUnlinkKeepsMetadata(t *testing.T) {
	errUnlink := errors.New("operation not permitted")
	const key = "logs/a"

	l := New().(*Local)
	if err := l.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	putOldWith(t, l, l, key, &common.Metadata{
		ContentType: "text/plain",
		Custom:      map[string]string{encryptionKeyID: "k1", "owner": "ops"},
	})
	l.unlinkData = func(*os.Root, string) error { return errUnlink }

	wantMetadata := func(step string, got *common.Metadata, err error) {
		t.Helper()
		if err != nil || got == nil {
			t.Fatalf("%s: metadata = %v, %v, want that of the object", step, got, err)
		}
		if got.ContentType != "text/plain" || got.Custom[encryptionKeyID] != "k1" || got.Custom["owner"] != "ops" {
			t.Fatalf("%s: metadata = %+v, want that of the object", step, got)
		}
	}
	listed, err := l.GetMetadata(t.Context(), key)
	wantMetadata("before", listed, err)
	name, err := l.archiveName(key)
	if err != nil {
		t.Fatal(err)
	}

	if err := l.DeleteIfUnmodified(t.Context(), key, listed.LastModified); !errors.Is(err, errUnlink) {
		t.Fatalf("DeleteIfUnmodified() = %v, want %v", err, errUnlink)
	}
	kept, err := l.GetMetadata(t.Context(), key)
	wantMetadata("source after the failed delete", kept, err)

	destination := &metadataStore{}
	for _, step := range []string{"first archive", "second archive"} {
		if err := l.ArchiveIfUnmodified(t.Context(), key, listed.LastModified, destination); !errors.Is(err, errUnlink) {
			t.Fatalf("%s: ArchiveIfUnmodified() = %v, want %v", step, err, errUnlink)
		}
		kept, err := l.GetMetadata(t.Context(), key)
		wantMetadata(step+", source", kept, err)
		wantMetadata(step+", copy", destination.metadata[name], nil)
	}

	l.unlinkData = nil
	if err := l.ArchiveIfUnmodified(t.Context(), key, listed.LastModified, destination); err != nil {
		t.Fatal(err)
	}
	wantMetadata("last archive, copy", destination.metadata[name], nil)
	if _, err := l.GetMetadata(t.Context(), key); !errors.Is(err, common.ErrMetadataNotFound) {
		t.Errorf("GetMetadata() after the archive = %v, want %v", err, common.ErrMetadataNotFound)
	}
}
