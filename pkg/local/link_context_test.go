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
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
)

// TestLinkStopsWithContext: a put whose link finds the name taken, and then
// free again, makes no second attempt once its context is done. Neither an
// object nor a temporary file stays.
func TestLinkStopsWithContext(t *testing.T) {
	for name, put := range map[string]func(ctx context.Context, l *Local) error{
		"PutIfAbsent": func(ctx context.Context, l *Local) error {
			return l.PutIfAbsent(ctx, condKey, strings.NewReader("new"), textMeta("text/new"))
		},
		"PutWithMetadata": func(ctx context.Context, l *Local) error {
			return l.PutWithMetadata(ctx, condKey, strings.NewReader("new"), textMeta("text/new"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			// The directory is there before, so that both puts leave it.
			if err := os.Mkdir(filepath.Join(dir, "dir"), 0750); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			links := 0
			l.linkFile = func(_ *os.Root, oldname, newname string) error {
				links++
				cancel()
				return linkError(oldname, newname, syscall.EEXIST)
			}

			if err := put(ctx, l); !errors.Is(err, context.Canceled) {
				t.Errorf("%s = %v, want %v", name, err, context.Canceled)
			}
			if links != 1 {
				t.Errorf("links = %d, want 1", links)
			}
			conditionaltest.RequireAbsent(t, l, condKey)
			requireFiles(t, filepath.Join(dir, "dir"))
		})
	}
}
