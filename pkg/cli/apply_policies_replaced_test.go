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

// printedBy runs apply and returns what it printed on stderr, and its error.
func printedBy(t *testing.T, apply func() error) (string, error) {
	t.Helper()
	stderr := os.Stderr
	t.Cleanup(func() { os.Stderr = stderr })
	printed, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = printed
	applyErr := apply()
	os.Stderr = stderr
	if err := printed.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(printed.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out), applyErr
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

			ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal, BackendPath: dir}}
			out, err := printedBy(t, ctx.ApplyPoliciesCommand)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "logs/a") {
				t.Errorf("printed %q, want nothing about the replaced object", out)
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
// conditional delete and archive the pass acts on nothing and names every
// policy it left out.
func TestApplyLocalPolicies_NoConditionalDelete(t *testing.T) {
	inner := newMetadataStorage()
	for _, key := range []string{"logs/a", "data/a"} {
		inner.data[key] = []byte("old")
		inner.metadata[key] = &common.Metadata{Size: 3, LastModified: time.Now().Add(-48 * time.Hour)}
	}
	// An archive that is attempted fails, which the pass would print.
	inner.archiveErr = errors.New("archived without a condition")
	ctx := &CommandContext{Storage: struct{ common.Storage }{inner}, Config: &Config{Backend: BackendLocal}}
	expire := common.LifecyclePolicy{ID: "expire", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	keepCopy := common.LifecyclePolicy{ID: "keep-copy", Prefix: "data/", Retention: time.Hour, Action: "archive", Destination: &mockArchiver{}}

	for name, tt := range map[string]struct {
		policies []common.LifecyclePolicy
		named    string
	}{
		"delete only":        {[]common.LifecyclePolicy{expire}, `["expire"]`},
		"delete and archive": {[]common.LifecyclePolicy{expire, keepCopy}, `["expire" "keep-copy"]`},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := printedBy(t, func() error { return ctx.applyLocalPolicies(tt.policies) })
			if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), tt.named) {
				t.Errorf("error = %v, want ErrNotSupported naming %s", err, tt.named)
			}
			if out != "" {
				t.Errorf("printed %q, want nothing", out)
			}
			if _, ok := inner.data["logs/a"]; !ok {
				t.Error("logs/a was deleted")
			}
		})
	}
}

// TestApplyPoliciesCommand_LocalArchiveNeedsReadBack: an archive policy whose
// destination cannot be read back archives nothing, its objects stay, the
// error names it once and nothing is printed, and another policy is applied.
func TestApplyPoliciesCommand_LocalArchiveNeedsReadBack(t *testing.T) {
	dir := t.TempDir()
	store, ok := local.New().(*local.Local)
	if !ok {
		t.Fatal("local.New() is not a *local.Local")
	}
	if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"data/a", "data/b", "logs/a"} {
		if err := store.Put(key, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
	}
	for _, policy := range []common.LifecyclePolicy{
		{ID: "to-glacier", Prefix: "data/", Retention: 1, Action: "archive", Destination: &mockArchiver{}},
		{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
	} {
		if err := store.AddPolicy(policy); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(10 * time.Millisecond)

	ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal, BackendPath: dir}}
	out, err := printedBy(t, ctx.ApplyPoliciesCommand)
	if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), `["to-glacier"]`) {
		t.Errorf("error = %v, want ErrNotSupported naming the archive policy once", err)
	}
	if out != "" {
		t.Errorf("printed %q, want nothing beside the returned error", out)
	}
	for key, want := range map[string]bool{"data/a": true, "data/b": true, "logs/a": false} {
		if got, err := store.Exists(context.Background(), key); err != nil || got != want {
			t.Errorf("%s exists = %v, %v, want %v", key, got, err, want)
		}
	}
}

// answeringArchiver is a storage whose conditional archive always answers err.
// TestApplyPoliciesCommand_LocalArchiveWithoutDestination: the policy file does
// not keep a destination, so a store opened again leaves the archive policy out
// and names it, also when none of its objects is due. The other policy is
// applied.
func TestApplyPoliciesCommand_LocalArchiveWithoutDestination(t *testing.T) {
	for name, retention := range map[string]time.Duration{"object due": 1, "no object due": time.Hour} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			open := func() *local.Local {
				store, ok := local.New().(*local.Local)
				if !ok {
					t.Fatal("local.New() is not a *local.Local")
				}
				if err := store.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
					t.Fatal(err)
				}
				return store
			}
			before := open()
			for _, policy := range []common.LifecyclePolicy{
				{ID: "keep-copy", Prefix: "data/", Retention: retention, Action: "archive", Destination: &mockArchiver{}},
				{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
			} {
				if err := before.AddPolicy(policy); err != nil {
					t.Fatal(err)
				}
			}
			for _, key := range []string{"data/a", "logs/a"} {
				if err := before.Put(key, strings.NewReader("old")); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(10 * time.Millisecond)

			store := open()
			ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal, BackendPath: dir}}
			out, err := printedBy(t, ctx.ApplyPoliciesCommand)
			if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), `["keep-copy"]`) {
				t.Errorf("error = %v, want ErrNotSupported naming the archive policy only", err)
			}
			if out != "" {
				t.Errorf("printed %q, want nothing beside the returned error", out)
			}
			for key, want := range map[string]bool{"data/a": true, "logs/a": false} {
				if got, err := store.Exists(context.Background(), key); err != nil || got != want {
					t.Errorf("%s exists = %v, %v, want %v", key, got, err, want)
				}
			}
		})
	}
}

// TestActIfUnmodified_ArchiveWithoutDestination: the action itself answers
// common.ErrNotSupported and does not reach the storage.
func TestActIfUnmodified_ArchiveWithoutDestination(t *testing.T) {
	store := &answeringArchiver{metadataStorage: newMetadataStorage()}
	ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal}}
	err := ctx.actIfUnmodified(context.Background(), &common.LifecyclePolicy{ID: "p", Action: "archive"},
		&common.ObjectInfo{Key: "a", Metadata: &common.Metadata{}})
	if !errors.Is(err, common.ErrNotSupported) || store.calls != 0 {
		t.Errorf("error = %v after %d archive calls, want ErrNotSupported after none", err, store.calls)
	}
}

type answeringArchiver struct {
	*metadataStorage
	err   error
	calls int
}

func (a *answeringArchiver) ArchiveIfUnmodified(context.Context, string, time.Time, common.Archiver) error {
	a.calls++
	return a.err
}

// TestApplyLocalPolicies_ArchiveAnswers: what the pass does with each class of
// error a conditional archive answers, over two expired objects and a second
// policy that deletes.
func TestApplyLocalPolicies_ArchiveAnswers(t *testing.T) {
	for name, tt := range map[string]struct {
		answer  error
		calls   int
		printed int  // lines on stderr
		stops   bool // the pass returns the answer and the delete policy does not run
	}{
		"object changed": {answer: common.ErrObjectChanged, calls: 2},
		"object gone":    {answer: common.ErrKeyNotFound, calls: 2},
		"other error":    {answer: errors.New("disk full"), calls: 2, printed: 2},
		"unavailable":    {answer: common.ErrUnavailable, calls: 1, stops: true},
	} {
		t.Run(name, func(t *testing.T) {
			store := &answeringArchiver{metadataStorage: newMetadataStorage(), err: tt.answer}
			for _, key := range []string{"data/a", "data/b", "logs/a"} {
				store.data[key] = []byte("old")
				store.metadata[key] = &common.Metadata{Size: 3, LastModified: time.Now().Add(-48 * time.Hour)}
			}
			ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal}}
			out, err := printedBy(t, func() error {
				return ctx.applyLocalPolicies([]common.LifecyclePolicy{
					{ID: "keep-copy", Prefix: "data/", Retention: time.Hour, Action: "archive", Destination: &mockArchiver{}},
					{ID: "expire", Prefix: "logs/", Retention: time.Hour, Action: "delete"},
				})
			})
			if tt.stops != (err != nil) || (tt.stops && !errors.Is(err, tt.answer)) {
				t.Errorf("error = %v, want the answer returned: %v", err, tt.stops)
			}
			if store.calls != tt.calls {
				t.Errorf("%d archive calls, want %d", store.calls, tt.calls)
			}
			if got := strings.Count(out, "Error archiving data/"); got != tt.printed || strings.Count(out, "\n") != tt.printed {
				t.Errorf("printed %q, want %d lines", out, tt.printed)
			}
			if _, kept := store.data["logs/a"]; kept != tt.stops {
				t.Errorf("logs/a kept = %v, want %v", kept, tt.stops)
			}
		})
	}
}
