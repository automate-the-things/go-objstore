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

//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package local

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestTryLockFile_ReportsNoLock: a caller never takes an unlocked file for a
// locked one.
func TestTryLockFile_ReportsNoLock(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "a.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()

	for _, exclusive := range []bool{false, true} {
		locked, err := tryLockFile(file, exclusive)
		if locked || !errors.Is(err, common.ErrNotSupported) {
			t.Errorf("tryLockFile(exclusive=%v) = %v, %v, want false, ErrNotSupported", exclusive, locked, err)
		}
	}
}

// TestLocal_DeleteIfUnmodifiedOnThisPlatform: with the platform's own lock
// functions writers go on and the conditional delete keeps the object.
func TestLocal_DeleteIfUnmodifiedOnThisPlatform(t *testing.T) {
	l := newConfigured(t, t.TempDir())
	defer l.Close()
	if err := l.Put("a", bytes.NewBufferString("x")); err != nil {
		t.Fatal(err)
	}
	seen, err := l.ObservedMetadata(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}

	if err := l.DeleteIfUnmodified(t.Context(), "a", seen.LastModified); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("DeleteIfUnmodified() = %v, want ErrNotSupported", err)
	}
	wantContent(t, l, "a", "x")
}
