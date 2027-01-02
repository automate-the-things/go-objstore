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

package objstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// contentETagStore is a real store with the methods of common.Storage only.
// Like S3 it reports an ETag of the content, so an object put again with the
// same bytes keeps its ETag. listed, when set, runs after each listing.
type contentETagStore struct {
	common.Storage
	listed   func()
	listings int
}

func (c *contentETagStore) withETag(key string, md *common.Metadata) (*common.Metadata, error) {
	r, err := c.Get(key)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(r)
	if err := errors.Join(err, r.Close()); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	tagged := *md
	tagged.ETag = hex.EncodeToString(sum[:])
	return &tagged, nil
}

func (c *contentETagStore) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	md, err := c.Storage.GetMetadata(ctx, key)
	if err != nil {
		return nil, err
	}
	return c.withETag(key, md)
}

func (c *contentETagStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	c.listings++
	page, err := c.Storage.ListWithOptions(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, obj := range page.Objects {
		if obj.Metadata, err = c.withETag(obj.Key, obj.Metadata); err != nil {
			return nil, err
		}
	}
	if c.listed != nil {
		c.listed()
	}
	return page, nil
}

// expiredObjects returns a memory store that holds the keys, each older than
// the retention of the policies.
func expiredObjects(t *testing.T, policies []common.LifecyclePolicy, keys ...string) common.Storage {
	t.Helper()
	mem := memory.New()
	for _, key := range keys {
		if err := mem.Put(key, strings.NewReader("same bytes")); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range policies {
		if err := mem.AddPolicy(p); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(time.Millisecond)
	return mem
}

// applyTo runs one pass over backend, named "store", and fails the test for
// any object the pass reports.
func applyTo(t *testing.T, backend common.Storage) (*ApplyPoliciesResult, error) {
	t.Helper()
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"store": backend}, DefaultBackend: "store"}); err != nil {
		t.Fatal(err)
	}
	return ApplyPolicies(context.Background(), "", func(key, action string, err error) {
		t.Errorf("%s %s: %v", action, key, err)
	})
}

// wantNotSupported checks that err says the backend "store" does not support
// the policy id.
func wantNotSupported(t *testing.T, err error, id string) {
	t.Helper()
	if !errors.Is(err, common.ErrNotSupported) || errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("error = %v, want common.ErrNotSupported and not errors.ErrUnsupported", err)
	}
	if got := common.Classify(err); got != common.CodeUnimplemented {
		t.Errorf("Classify = %v, want CodeUnimplemented", got)
	}
	for _, name := range []string{`"store"`, `"` + id + `"`} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}

func wantStored(t *testing.T, store common.Storage, want map[string]bool) {
	t.Helper()
	for key, stored := range want {
		if got, err := store.Exists(context.Background(), key); err != nil || got != stored {
			t.Errorf("%s exists = %v, %v, want %v", key, got, err, stored)
		}
	}
}

// TestApplyPolicies_NoConditionalDeleteDeletesNothing: an ETag of the content
// is the same for an object put again with the same bytes, so a pass never
// deletes by it: a backend without a conditional delete keeps every object and
// the pass says why (#224).
func TestApplyPolicies_NoConditionalDeleteDeletesNothing(t *testing.T) {
	mem := expiredObjects(t, []common.LifecyclePolicy{{ID: "expire", Retention: 1, Action: "delete"}}, "a", "b")
	backend := &contentETagStore{Storage: mem, listed: func() {
		if err := mem.Put("a", strings.NewReader("same bytes")); err != nil {
			t.Error(err)
		}
	}}

	result, err := applyTo(t, backend)
	wantNotSupported(t, err, "expire")
	if result == nil || result.PoliciesCount != 1 || result.ObjectsProcessed != 0 {
		t.Errorf("result = %+v, want one policy and no object", result)
	}
	wantStored(t, mem, map[string]bool{"a": true, "b": true})
}

// TestApplyPolicies_AppliesPoliciesTheBackendCan: a policy the backend cannot
// apply is left out and named, and the pass applies the others.
func TestApplyPolicies_AppliesPoliciesTheBackendCan(t *testing.T) {
	archiver := newRecordingArchiver(t)
	policies := []common.LifecyclePolicy{
		{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
		{ID: "keep-copy", Prefix: "data/", Retention: 1, Action: "archive", Destination: archiver},
	}
	mem := expiredObjects(t, policies, "logs/a", "data/a")

	result, err := applyTo(t, mem)
	wantNotSupported(t, err, "keep-copy")
	if strings.Contains(err.Error(), "expire") {
		t.Errorf("error %q names the policy that was applied", err)
	}
	if result == nil || result.PoliciesCount != 2 || result.ObjectsProcessed != 1 {
		t.Errorf("result = %+v, want two policies and one object", result)
	}
	if len(archiver.keys) != 0 {
		t.Errorf("archived %v, want nothing", archiver.keys)
	}
	wantStored(t, mem, map[string]bool{"logs/a": false, "data/a": true})
}

// TestApplyPolicies_EncryptedBackendWithoutConditionalDelete: the encryption
// wrapper does not hide that the store under it has neither a conditional
// delete nor a conditional archive, so the pass ends before any listing.
func TestApplyPolicies_EncryptedBackendWithoutConditionalDelete(t *testing.T) {
	for name, depth := range map[string]int{"wrapped once": 1, "wrapped twice": 2} {
		t.Run(name, func(t *testing.T) {
			archiver := newRecordingArchiver(t)
			mem := expiredObjects(t, []common.LifecyclePolicy{
				{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
				{ID: "keep-copy", Prefix: "data/", Retention: 1, Action: "archive", Destination: archiver},
			}, "logs/a", "data/a")
			inner := &contentETagStore{Storage: mem}
			var backend common.Storage = inner
			for range depth {
				backend = common.NewEncryptedStorage(backend, stubEncrypterFactory{})
			}

			result, err := applyTo(t, backend)
			wantNotSupported(t, err, "expire")
			wantNotSupported(t, err, "keep-copy")
			if result == nil || result.PoliciesCount != 2 || result.ObjectsProcessed != 0 {
				t.Errorf("result = %+v, want two policies and no object", result)
			}
			if inner.listings != 0 {
				t.Errorf("the store saw %d listings, want none", inner.listings)
			}
			if len(archiver.keys) != 0 {
				t.Errorf("archived %v, want nothing", archiver.keys)
			}
			wantStored(t, mem, map[string]bool{"logs/a": true, "data/a": true})
		})
	}
}
