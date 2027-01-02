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
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestInterruptedPut_DirectArchive: the sidecar beside the data of a write that
// stopped describes other data, so a direct archive sends neither and leaves an
// earlier copy as it is. The next complete write of the key can be archived.
func TestInterruptedPut_DirectArchive(t *testing.T) {
	const key = "logs/a"
	l := stopBetweenRenames(t, t.TempDir(), key)
	destination := openStores(t, t.TempDir(), 1)[0]
	if err := destination.Put(key, strings.NewReader("earlier copy")); err != nil {
		t.Fatal(err)
	}

	var unusable *sidecarError
	if err := l.Archive(key, destination); !errors.Is(err, errUnfinishedPublish) || !errors.As(err, &unusable) {
		t.Errorf("Archive() = %v, want a sidecarError with errUnfinishedPublish", err)
	}
	wantContent(t, destination, key, "earlier copy")
	wantContent(t, l, key, unfinishedBody)

	if err := l.Put(key, strings.NewReader("complete")); err != nil {
		t.Fatal(err)
	}
	if err := l.Archive(key, destination); err != nil {
		t.Errorf("Archive() after a complete write = %v", err)
	}
	wantContent(t, destination, key, "complete")
}

// TestInterruptedPut_DirectArchiveOfNoObject: a write that stopped before its
// first rename leaves a marker and no object, and the archive says so.
func TestInterruptedPut_DirectArchiveOfNoObject(t *testing.T) {
	const key = "a"
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	if err := os.WriteFile(filepath.Join(dir, unfinishedName(key)), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := l.Archive(key, &metadataStore{}); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("Archive() = %v, want ErrKeyNotFound", err)
	}
}
