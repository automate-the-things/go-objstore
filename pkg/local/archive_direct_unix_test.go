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
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestArchiveDirect_EncryptedObjectReadableAfterKeyChange: the copy a direct
// Archive makes has the metadata of the object, so an encrypted one opens with
// the key it was written with after the default key changed. The source stays.
func TestArchiveDirect_EncryptedObjectReadableAfterKeyChange(t *testing.T) {
	const key = "logs/a"
	for _, atRest := range []bool{false, true} {
		t.Run(fmt.Sprintf("at rest %v", atRest), func(t *testing.T) {
			l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
			if atRest {
				l.SetAtRestEncrypterFactory(atRestFactory())
			}
			source := common.NewEncryptedStorage(l, rotatedFactory("first"))
			putOldWith(t, source, l, key, &common.Metadata{
				ContentType:     "text/plain",
				ContentEncoding: "identity",
				Custom:          map[string]string{"Owner": "ops"},
			})

			if err := source.Archive(key, destination); err != nil {
				t.Fatal(err)
			}

			requireSource(t, l, key, true)
			wantPlain(t, source, key, "old")
			wantPlain(t, common.NewEncryptedStorage(destination, rotatedFactory("second")), key, "old")
			md, err := destination.GetMetadata(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			if md.ContentType != "text/plain" || md.ContentEncoding != "identity" {
				t.Errorf("content type %q and encoding %q, want those of the source", md.ContentType, md.ContentEncoding)
			}
			want := map[string]string{"Owner": "ops", "encryption_key_id": "first", "encryption_algorithm": "TEST"}
			if !maps.Equal(md.Custom, want) {
				t.Errorf("custom metadata %v, want %v", md.Custom, want)
			}
		})
	}
}

// TestArchiveDirect_DestinationWithoutMetadataCalls: a destination that has
// only Put would lose the key ID of an encrypted object, so nothing is copied
// to it. It still takes an object without one.
func TestArchiveDirect_DestinationWithoutMetadataCalls(t *testing.T) {
	const encrypted, plain = "logs/a", "logs/b"
	l := openStores(t, t.TempDir(), 1)[0]
	putOldWith(t, common.NewEncryptedStorage(l, rotatedFactory("first")), l, encrypted, nil)
	putOldWith(t, l, l, plain, &common.Metadata{Custom: map[string]string{"owner": "ops"}})
	destination := &archiveStore{}

	if err := l.Archive(encrypted, destination); !errors.Is(err, errArchiveMetadata) || errors.Is(err, errArchiveNotVerified) {
		t.Errorf("Archive(encrypted) = %v, want errArchiveMetadata only", err)
	}
	if len(destination.puts) != 0 {
		t.Errorf("Put for %v, want no copy", destination.puts)
	}
	if err := l.Archive(plain, destination); err != nil {
		t.Errorf("Archive(plain) = %v", err)
	}
	if got := destination.bodies[plain]; got != "old" {
		t.Errorf("archived %q, want %q", got, "old")
	}
	requireSource(t, l, encrypted, true)
	requireSource(t, l, plain, true)
}

// TestArchiveDirect_UnreadableMetadata: a sidecar that does not parse may name
// the key of an encrypted object, so the object is not copied without it.
func TestArchiveDirect_UnreadableMetadata(t *testing.T) {
	const key = "logs/a"
	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, key)
	if err := os.WriteFile(filepath.Join(l.path, key)+metadataSuffix, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	destination := &metadataStore{}
	if err := l.Archive(key, destination); err == nil {
		t.Error("Archive() = nil, want the error reading the metadata")
	}
	if len(destination.puts) != 0 {
		t.Errorf("Put for %v, want no copy", destination.puts)
	}
	requireSource(t, l, key, true)
}

// TestArchiveDirect_ReadOnlyStore: a process that may not create the lock files
// still copies from a store it can read.
func TestArchiveDirect_ReadOnlyStore(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write to a read-only directory")
	}
	const key = "logs/a"
	dir := t.TempDir()
	writer := openStores(t, dir, 1)[0]
	putOldWith(t, writer, writer, key, &common.Metadata{ContentType: "text/plain"})
	for _, name := range storeFiles() {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

	destination := &metadataStore{}
	if err := openStores(t, dir, 1)[0].Archive(key, destination); err != nil {
		t.Fatalf("Archive() from a read-only store = %v", err)
	}
	if got := destination.bodies[key]; got != "old" {
		t.Errorf("archived %q, want %q", got, "old")
	}
	if md := destination.metadata[key]; md == nil || md.ContentType != "text/plain" {
		t.Errorf("archived metadata %+v, want the content type of the source", md)
	}
}

// TestArchiveDirect_StoreLock: the data and the metadata are read under the
// store lock, so they belong to one revision. A store that cannot have the
// lock, because of its platform or because it is read-only, is copied without
// it; one whose lock is held is not.
func TestArchiveDirect_StoreLock(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		lockErr error
		copies  int
	}{
		"no lock on the platform": {common.ErrNotSupported, 1},
		"no permission":           {os.ErrPermission, 1},
		"read-only file system":   {syscall.EROFS, 1},
		"held":                    {common.ErrUnavailable, 0},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldObject(t, l, key)
			old := lockStoreFile
			t.Cleanup(func() { lockStoreFile = old })
			asked := false
			lockStoreFile = func(_ *Local, _ context.Context, exclusive bool) (func(), error) {
				asked = exclusive
				return nil, fmt.Errorf("the store lock: %w", tc.lockErr)
			}
			destination := &metadataStore{}
			err := l.Archive(key, destination)
			if tc.copies == 1 && err != nil {
				t.Errorf("Archive() = %v", err)
			}
			if tc.copies == 0 && !errors.Is(err, tc.lockErr) {
				t.Errorf("Archive() = %v, want %v", err, tc.lockErr)
			}
			if !asked {
				t.Error("Archive did not ask for the exclusive store lock")
			}
			if len(destination.puts) != tc.copies {
				t.Errorf("%d copies, want %d", len(destination.puts), tc.copies)
			}
			requireSource(t, l, key, true)
		})
	}
}
