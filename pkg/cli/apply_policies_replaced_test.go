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

//go:build local

package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// replacedStore is a local store beside which another store works: listed runs
// after a listing and checked after the pass has looked at an object again.
type replacedStore struct {
	*local.Local
	listed  func()
	checked func(key string)
}

func (r *replacedStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := r.Local.ListWithOptions(ctx, opts)
	if r.listed != nil {
		r.listed()
	}
	return page, err
}

func (r *replacedStore) ObservedMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	md, err := r.Local.ObservedMetadata(ctx, key)
	if r.checked != nil {
		r.checked(key)
	}
	return md, err
}

// TestApplyPoliciesCommand_LocalLeavesReplacedObject: an expired object that a
// second store on the same directory replaces during the CLI's own pass keeps
// its new content, nothing is printed for it, and another expired object is
// deleted.
func TestApplyPoliciesCommand_LocalLeavesReplacedObject(t *testing.T) {
	for _, when := range []string{"after the listing", "just before the delete"} {
		t.Run(when, func(t *testing.T) {
			dir := t.TempDir()
			open := func() *local.Local {
				store, ok := local.New().(*local.Local)
				if !ok {
					t.Fatal("local.New() is not a *local.Local")
				}
				if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
					t.Fatal(err)
				}
				return store
			}
			store, server := &replacedStore{Local: open()}, open()
			for _, key := range []string{"logs/a", "logs/b"} {
				if err := store.Put(key, strings.NewReader("old")); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: 1, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
			replace := func() {
				if err := server.Put("logs/a", strings.NewReader("fresh")); err != nil {
					t.Error(err)
				}
			}
			if when == "after the listing" {
				store.listed = replace
			} else {
				store.checked = func(key string) {
					if key == "logs/a" {
						replace()
					}
				}
			}

			stderr := os.Stderr
			t.Cleanup(func() { os.Stderr = stderr })
			printed, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			os.Stderr = printed
			ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal, BackendPath: dir}}
			applyErr := ctx.ApplyPoliciesCommand()
			os.Stderr = stderr
			if err := errors.Join(applyErr, printed.Close()); err != nil {
				t.Fatal(err)
			}

			if out, err := os.ReadFile(printed.Name()); err != nil || strings.Contains(string(out), "logs/a") {
				t.Errorf("printed %q, %v, want nothing about the replaced object", out, err)
			}
			r, err := server.Get("logs/a")
			if err != nil {
				t.Fatalf("the replacement was deleted: %v", err)
			}
			data, err := io.ReadAll(r)
			if err := errors.Join(err, r.Close()); err != nil {
				t.Fatal(err)
			}
			if string(data) != "fresh" {
				t.Errorf("logs/a = %q, want the replacement", data)
			}
			if got, err := server.Exists(context.Background(), "logs/b"); err != nil || got {
				t.Errorf("logs/b exists = %v, %v, want it deleted", got, err)
			}
		})
	}
}

// TestApplyLocalPolicies_NoConditionalDelete: on a storage without a
// conditional delete the pass deletes nothing, still archives, and names the
// policy it left out.
func TestApplyLocalPolicies_NoConditionalDelete(t *testing.T) {
	inner := newMetadataStorage()
	for _, key := range []string{"logs/a", "data/a"} {
		inner.data[key] = []byte("old")
		inner.metadata[key] = &common.Metadata{Size: 3, LastModified: time.Now().Add(-48 * time.Hour)}
	}
	ctx := &CommandContext{Storage: struct{ common.Storage }{inner}, Config: &Config{Backend: BackendLocal}}
	expire := common.LifecyclePolicy{ID: "expire", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	keepCopy := common.LifecyclePolicy{ID: "keep-copy", Prefix: "data/", Retention: time.Hour, Action: "archive", Destination: &mockArchiver{}}

	for name, policies := range map[string][]common.LifecyclePolicy{
		"delete only":        {expire},
		"delete and archive": {expire, keepCopy},
	} {
		t.Run(name, func(t *testing.T) {
			err := ctx.applyLocalPolicies(policies)
			if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), `"expire"`) || strings.Contains(err.Error(), "keep-copy") {
				t.Errorf("error = %v, want ErrNotSupported naming the delete policy only", err)
			}
			if _, ok := inner.data["logs/a"]; !ok {
				t.Error("logs/a was deleted")
			}
		})
	}
}
