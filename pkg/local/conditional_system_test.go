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

package local

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// needsCreate skips a test of the create-only put on a system where the
// backend has none.
func needsCreate(t *testing.T) {
	t.Helper()
	if !createOnlyOn(runtime.GOOS) {
		t.Skip("the local backend has no create-only put on " + runtime.GOOS)
	}
}

// needsCall is needsCreate for the case name of a test over several calls.
func needsCall(t *testing.T, name string) {
	t.Helper()
	if name == "PutIfAbsent" {
		needsCreate(t)
	}
}

func TestPutIfAbsentSupportedSystems(t *testing.T) {
	for system, want := range map[string]bool{
		"linux":   true,
		"android": false,
		"darwin":  false,
		"windows": false,
		"unknown": false,
		"":        false,
	} {
		if got := createOnlyOn(system); got != want {
			t.Errorf("createOnlyOn(%q) = %v, want %v", system, got, want)
		}
	}
}

// TestPutIfAbsentOffLinux: on any other system the create-only put is refused
// before the body is read, for a free key and for a taken one, and it stores
// nothing. The last case takes the system of this run.
func TestPutIfAbsentOffLinux(t *testing.T) {
	systems := []string{"android", "darwin", "windows"}
	if runtime.GOOS != "linux" {
		systems = append(systems, "")
	}
	for _, system := range systems {
		t.Run("system="+system, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			l.system = system
			refused := func() {
				t.Helper()
				err := l.PutIfAbsent(context.Background(), condKey, conditionaltest.UnreadReader(t), textMeta("text/new"))
				if !errors.Is(err, common.ErrNotSupported) {
					t.Errorf("PutIfAbsent = %v, want %v", err, common.ErrNotSupported)
				}
			}
			refused()
			requireFiles(t, dir)

			if err := l.PutWithMetadata(context.Background(), condKey, strings.NewReader("old"), textMeta("text/old")); err != nil {
				t.Fatal(err)
			}
			refused()
			conditionaltest.RequireObject(t, l, condKey, "old", "text/old")
			requireFiles(t, dir, "dir", condKey, condKey+metadataSuffix)
		})
	}
}
