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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLinkStopsWithContext: a put whose link finds the name taken, and then
// free again, makes no second attempt once its context is done. Neither an
// object nor a temporary file stays.
// TestPutIfAbsentCancelledBeforeLink: a create whose context ends after its body
// is written, and before the first link, publishes nothing. No temporary file
// stays, and a later create takes the key.
func TestPutIfAbsentCancelledBeforeLink(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reached := false
	l.beforePublish = func() {
		reached = true
		cancel()
	}
	err := l.PutIfAbsent(ctx, condKey, strings.NewReader("new"), textMeta("text/new"))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("PutIfAbsent = %v, want %v", err, context.Canceled)
	}
	if !reached {
		t.Error("the hook before the link did not run")
	}
	conditionaltest.RequireAbsent(t, l, condKey)
	requireFiles(t, dir)

	l.beforePublish = nil
	if err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("later"), textMeta("text/later")); err != nil {
		t.Fatalf("PutIfAbsent with a new context: %v", err)
	}
	conditionaltest.RequireObject(t, l, condKey, "later", "text/later")
}

// TestPutIfAbsentCancelledDuringNameLookup: a create whose context ends while
// the name is looked up for the last time makes no link.
func TestPutIfAbsentCancelledDuringNameLookup(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	staged := false
	l.beforePublish = func() { staged = true }
	l.lstat = func(root *os.Root, name string) (fs.FileInfo, error) {
		if staged && name == rootName(condKey) {
			cancel()
		}
		return root.Lstat(name)
	}
	l.linkFile = func(root *os.Root, oldname, newname string) error {
		t.Error("a link was made after the context ended")
		return root.Link(oldname, newname)
	}
	err := l.PutIfAbsent(ctx, condKey, strings.NewReader("new"), textMeta("text/new"))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("PutIfAbsent = %v, want %v", err, context.Canceled)
	}
	l.lstat = nil
	conditionaltest.RequireAbsent(t, l, condKey)
	requireFiles(t, dir)
}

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
			needsCall(t, name)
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

// TestCompleteStopsWithContext: the completion of a multipart upload makes no
// second attempt to link the object once its context is done. No object stays,
// and the upload can still be completed with a new context.
func TestCompleteStopsWithContext(t *testing.T) {
	dir := t.TempDir()
	l := newConfigured(t, dir)
	// The directory is there before, so that the completion leaves it.
	if err := os.Mkdir(filepath.Join(dir, "dir"), 0750); err != nil {
		t.Fatal(err)
	}
	id, err := l.InitiateMultipartUpload(context.Background(), condKey, textMeta("text/new"))
	if err != nil {
		t.Fatal(err)
	}
	part, err := l.UploadPart(context.Background(), condKey, id, 1, strings.NewReader("new"), 3)
	if err != nil {
		t.Fatal(err)
	}
	parts := []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	links := 0
	l.linkFile = func(_ *os.Root, oldname, newname string) error {
		links++
		cancel()
		return linkError(oldname, newname, syscall.EEXIST)
	}
	if err := l.CompleteMultipartUpload(ctx, condKey, id, parts); !errors.Is(err, context.Canceled) {
		t.Errorf("CompleteMultipartUpload = %v, want %v", err, context.Canceled)
	}
	if links != 1 {
		t.Errorf("links = %d, want 1", links)
	}
	conditionaltest.RequireAbsent(t, l, condKey)
	requireFiles(t, filepath.Join(dir, "dir"))

	l.linkFile = nil
	if err := l.CompleteMultipartUpload(context.Background(), condKey, id, parts); err != nil {
		t.Fatalf("CompleteMultipartUpload with a new context: %v", err)
	}
	conditionaltest.RequireObject(t, l, condKey, "new", "text/new")
}
