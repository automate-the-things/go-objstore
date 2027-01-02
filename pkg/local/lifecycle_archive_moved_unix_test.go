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
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestArchive_DestinationLinkMovedAfterOpening: a destination opened through a
// link to a directory in the store still writes there when the link leads
// elsewhere. No archive goes to it, and the object stays.
func TestArchive_DestinationLinkMovedAfterOpening(t *testing.T) {
	const key = "logs/a"
	for name, encrypted := range map[string]bool{"plain": false, "encrypted": true} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			inside, outside := filepath.Join(dir, "store", "archive"), filepath.Join(dir, "outside")
			for _, path := range []string{inside, outside} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(dir, "link")
			if err := os.Symlink(inside, link); err != nil {
				t.Fatal(err)
			}
			l, inner := openStores(t, filepath.Join(dir, "store"), 1)[0], openStores(t, link, 1)[0]
			var destination common.Storage = inner
			if encrypted {
				destination = common.NewEncryptedStorage(inner, rotatedFactory("first"))
			}
			putOldObject(t, l, key)
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}

			if err := l.Archive(key, destination); !errors.Is(err, errStoreMoved) {
				t.Errorf("Archive() = %v, want errStoreMoved", err)
			}
			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errStoreMoved) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errStoreMoved", err)
			}
			mustAddPolicy(t, l, archivePolicy(destination))
			l.processLifecycle(t.Context())
			requireSource(t, l, key, true)
			copies, err := inner.List("")
			if err != nil {
				t.Fatal(err)
			}
			if len(copies) != 0 {
				t.Errorf("the destination holds %v, want nothing", copies)
			}
		})
	}
}
