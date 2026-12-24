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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// writeCalls are the calls that write an object or its metadata. Each writes
// body, which is read only when the write is not refused up front.
var writeCalls = map[string]func(l *Local, key string, body io.Reader) error{
	"Put": func(l *Local, key string, body io.Reader) error {
		return l.PutWithMetadata(context.Background(), key, body, nil)
	},
	"PutIfAbsent": func(l *Local, key string, body io.Reader) error {
		return l.PutIfAbsent(context.Background(), key, body, nil)
	},
	"UpdateMetadata": func(l *Local, key string, _ io.Reader) error {
		return l.UpdateMetadata(context.Background(), key, textMeta("text/new"))
	},
	"InitiateMultipartUpload": func(l *Local, key string, _ io.Reader) error {
		_, err := l.InitiateMultipartUpload(context.Background(), key, nil)
		return err
	},
}

func requireRefusedKey(t *testing.T, err error) {
	t.Helper()
	var ve *common.ValidationError
	if !errors.As(err, &ve) || ve.Field != "key" {
		t.Errorf("err = %v, want a ValidationError for the key", err)
	}
}

// linkDir makes a directory symlink name to target below dir.
func linkDir(t *testing.T, dir, target, name string) {
	t.Helper()
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func TestWriteThroughDirLinkRefused(t *testing.T) {
	for name, write := range writeCalls {
		for _, key := range []string{"link/key", "link/new", "link/a/b", "up/link/key", "dangling/key"} {
			t.Run(name+"/"+key, func(t *testing.T) {
				dir := t.TempDir()
				l := newConfigured(t, dir)
				if err := l.PutWithMetadata(context.Background(), "real/key", strings.NewReader("old"), textMeta("text/old")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(dir, "up"), 0750); err != nil {
					t.Fatal(err)
				}
				linkDir(t, dir, "real", "link")
				linkDir(t, dir, "../real", "up/link")
				linkDir(t, dir, "none", "dangling")
				before := filesBelow(t, dir)

				requireRefusedKey(t, write(l, key, strings.NewReader("new")))
				requireFiles(t, dir, before...)
				conditionaltest.RequireObject(t, l, "real/key", "old", "text/old")
			})
		}
	}
}

// moveBehindLink moves the directory "dir" away and leaves a link to it.
func moveBehindLink(t *testing.T, dir string) {
	t.Helper()
	if err := os.Rename(filepath.Join(dir, "dir"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	linkDir(t, dir, "moved", "dir")
}

// readHook runs before the first read of r.
type readHook struct {
	r    io.Reader
	hook func()
}

func (h *readHook) Read(p []byte) (int, error) {
	if h.hook != nil {
		h.hook()
		h.hook = nil
	}
	return h.r.Read(p)
}

// TestDirLinkDuringWriteRefused: the directory becomes a link after the first
// check, while the write reads its body.
func TestDirLinkDuringWriteRefused(t *testing.T) {
	for _, name := range []string{"Put", "PutIfAbsent"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			if err := l.PutWithMetadata(context.Background(), "dir/other", strings.NewReader("old"), textMeta("text/old")); err != nil {
				t.Fatal(err)
			}
			body := &readHook{r: strings.NewReader("new"), hook: func() { moveBehindLink(t, dir) }}
			requireRefusedKey(t, writeCalls[name](l, condKey, body))
			requireFiles(t, dir, "dir", "moved", "moved/other", "moved/other"+metadataSuffix)
			conditionaltest.RequireObject(t, l, "moved/other", "old", "text/old")
		})
	}
}

// TestCompleteThroughDirLinkRefused: the directory becomes a link after the
// upload started. The upload stays, so the caller can still abort it.
func TestCompleteThroughDirLinkRefused(t *testing.T) {
	dir := t.TempDir()
	l := newConfigured(t, dir)
	ctx := context.Background()
	if err := l.PutWithMetadata(ctx, condKey, strings.NewReader("old"), textMeta("text/old")); err != nil {
		t.Fatal(err)
	}
	id, err := l.InitiateMultipartUpload(ctx, condKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	part, err := l.UploadPart(ctx, condKey, id, 1, strings.NewReader("new"), 3)
	if err != nil {
		t.Fatal(err)
	}
	moveBehindLink(t, dir)

	requireRefusedKey(t, l.CompleteMultipartUpload(ctx, condKey, id, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}))
	conditionaltest.RequireObject(t, l, "moved/key", "old", "text/old")
	if err := l.AbortMultipartUpload(ctx, condKey, id); err != nil {
		t.Errorf("AbortMultipartUpload: %v", err)
	}
}

// TestWriteBelowLinkedRoot: only links below the root count.
func TestWriteBelowLinkedRoot(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "store"), 0750); err != nil {
		t.Fatal(err)
	}
	linkDir(t, base, "store", "root")
	l := newConfigured(t, filepath.Join(base, "root"))
	if err := l.PutWithMetadata(context.Background(), condKey, strings.NewReader("body"), textMeta("text/a")); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	conditionaltest.RequireObject(t, l, condKey, "body", "text/a")
}
