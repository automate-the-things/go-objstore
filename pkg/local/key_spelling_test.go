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
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// treeOf returns the content of every file below dir by its name.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	fsys := os.DirFS(dir)
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, name)
		tree[name] = string(b)
		return err
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return tree
}

// TestLocal_OneSpellingPerKey: every method that takes a key refuses one that
// is not in its cleaned form, and touches no file.
func TestLocal_OneSpellingPerKey(t *testing.T) {
	ctx := context.Background()
	l, _, dir := newClockedLocal(t, nil)
	for _, key := range []string{"a", "d/b"} {
		if err := l.Put(key, strings.NewReader("original")); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
	}
	id, err := l.InitiateMultipartUpload(ctx, "a", nil)
	if err != nil {
		t.Fatalf("InitiateMultipartUpload: %v", err)
	}
	before := treeOf(t, dir)
	body := func() io.Reader { return strings.NewReader("changed") }

	methods := map[string]func(key string) error{
		"Put":             func(key string) error { return l.Put(key, body()) },
		"PutWithContext":  func(key string) error { return l.PutWithContext(ctx, key, body()) },
		"PutWithMetadata": func(key string) error { return l.PutWithMetadata(ctx, key, body(), &common.Metadata{}) },
		"PutIfAbsent":     func(key string) error { return l.PutIfAbsent(ctx, key, body(), nil) },
		"Get":             func(key string) error { _, err := l.Get(key); return err },
		"GetWithContext":  func(key string) error { _, err := l.GetWithContext(ctx, key); return err },
		"GetMetadata":     func(key string) error { _, err := l.GetMetadata(ctx, key); return err },
		"UpdateMetadata":  func(key string) error { return l.UpdateMetadata(ctx, key, &common.Metadata{}) },
		"Delete":          l.Delete,
		"DeleteWithContext": func(key string) error {
			return l.DeleteWithContext(ctx, key)
		},
		"Exists":  func(key string) error { _, err := l.Exists(ctx, key); return err },
		"Archive": func(key string) error { return l.Archive(key, New()) },
		"InitiateMultipartUpload": func(key string) error {
			_, err := l.InitiateMultipartUpload(ctx, key, nil)
			return err
		},
		"UploadPart": func(key string) error {
			_, err := l.UploadPart(ctx, key, id, 1, body(), 7)
			return err
		},
		"CompleteMultipartUpload": func(key string) error {
			return l.CompleteMultipartUpload(ctx, key, id, nil)
		},
		"AbortMultipartUpload": func(key string) error { return l.AbortMultipartUpload(ctx, key, id) },
	}
	for name, call := range methods {
		t.Run(name, func(t *testing.T) {
			needsCall(t, name)
			for _, key := range []string{"./a", "a/", "a/.", "d/./b", "d//b", "d/b/", "new/", "./new"} {
				var invalid *common.ValidationError
				if err := call(key); !errors.As(err, &invalid) {
					t.Errorf("%s(%q) = %v, want a validation error", name, key, err)
				} else if invalid.Field != "key" {
					t.Errorf("%s(%q): field = %q, want key", name, key, invalid.Field)
				}
			}
			if after := treeOf(t, dir); !maps.Equal(before, after) {
				t.Errorf("%s changed the store: %v, want %v", name, after, before)
			}
		})
	}
}

// TestLocal_CleanedKeysWork: a key in its cleaned form is stored, listed and
// deleted, and a list prefix keeps its trailing slash.
func TestLocal_CleanedKeysWork(t *testing.T) {
	ctx := context.Background()
	l, _, _ := newClockedLocal(t, nil)
	keys := []string{".hidden", "a", "a.b/c", "d/b", "logs/x"}
	for _, key := range keys {
		if err := l.Put(key, strings.NewReader(key)); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
		r, err := l.Get(key)
		if err != nil {
			t.Fatalf("Get(%q): %v", key, err)
		}
		got, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil || string(got) != key {
			t.Errorf("Get(%q) = %q, %v", key, got, err)
		}
	}

	all, err := l.List("")
	slices.Sort(all)
	if err != nil || !slices.Equal(all, keys) {
		t.Errorf("List = %v, %v, want %v", all, err, keys)
	}
	logs, err := l.List("logs/")
	if err != nil || !slices.Equal(logs, []string{"logs/x"}) {
		t.Errorf("List(logs/) = %v, %v", logs, err)
	}
	page, err := l.ListWithOptions(ctx, &common.ListOptions{Prefix: "logs/"})
	if err != nil || len(page.Objects) != 1 || page.Objects[0].Key != "logs/x" {
		t.Errorf("ListWithOptions(logs/) = %+v, %v", page, err)
	}

	for _, key := range keys {
		if err := l.Delete(key); err != nil {
			t.Errorf("Delete(%q): %v", key, err)
		}
	}
}
