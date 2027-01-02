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

//go:build !linux

package local

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestPutIfAbsentOffLinux: the create-only put is refused before the body is
// read, for a free key and for a taken one, and it stores nothing.
func TestPutIfAbsentOffLinux(t *testing.T) {
	dir := t.TempDir()
	l := newConfigured(t, dir)
	refused := func(key string) {
		t.Helper()
		body := strings.NewReader("new")
		if err := l.PutIfAbsent(context.Background(), key, body, textMeta("text/new")); !errors.Is(err, common.ErrNotSupported) {
			t.Errorf("PutIfAbsent(%q) = %v, want %v", key, err, common.ErrNotSupported)
		}
		if body.Len() != len("new") {
			t.Errorf("PutIfAbsent(%q) read the body", key)
		}
	}
	refused(condKey)
	requireFiles(t, dir)

	if err := l.PutWithMetadata(context.Background(), condKey, strings.NewReader("old"), textMeta("text/old")); err != nil {
		t.Fatal(err)
	}
	refused(condKey)
	conditionaltest.RequireObject(t, l, condKey, "old", "text/old")
	requireFiles(t, dir, "dir", condKey, condKey+metadataSuffix)
}
