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
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// plainStore has only the methods of common.Storage, so a pass finds no
// conditional delete in it.
type plainStore struct{ common.Storage }

// conditionalStore is a plainStore that records the conditional deletes.
type conditionalStore struct {
	plainStore
	deleter common.ConditionalDeleter
	deleted map[string]time.Time
}

func (c conditionalStore) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	c.deleted[key] = lastModified
	return c.deleter.DeleteIfUnmodified(ctx, key, lastModified)
}

// bareListing lists the objects under prefix without metadata.
type bareListing struct {
	conditionalStore
	prefix string
}

func (b bareListing) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := b.conditionalStore.ListWithOptions(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, obj := range page.Objects {
		if strings.HasPrefix(obj.Key, b.prefix) {
			obj.Metadata = nil
		}
	}
	return page, nil
}

func newConditionalStore(t *testing.T) conditionalStore {
	t.Helper()
	mem := memory.New()
	deleter, ok := mem.(common.ConditionalDeleter)
	if !ok {
		t.Fatal("the memory store has no conditional delete")
	}
	return conditionalStore{plainStore: plainStore{mem}, deleter: deleter, deleted: make(map[string]time.Time)}
}

func wantExists(t *testing.T, store common.Storage, want map[string]bool) {
	t.Helper()
	for key, kept := range want {
		if got, err := store.Exists(t.Context(), key); err != nil || got != kept {
			t.Errorf("%s exists = %v, %v, want %v", key, got, err, kept)
		}
	}
}

// TestApplyPolicies_DeletesThroughConditionalDeleter: a pass deletes an expired
// object with the time it was listed with, and nothing on a backend that cannot
// delete on that condition.
func TestApplyPolicies_DeletesThroughConditionalDeleter(t *testing.T) {
	expire := []common.LifecyclePolicy{{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"}}

	store := newConditionalStore(t)
	fill(t, store, expire, "logs/a", "data/a")
	listed, err := store.GetMetadata(t.Context(), "logs/a")
	if err != nil {
		t.Fatal(err)
	}
	result, err := applyTo(t, store)
	if err != nil {
		t.Fatal(err)
	}
	if result.ObjectsProcessed != 1 || len(store.deleted) != 1 || !store.deleted["logs/a"].Equal(listed.LastModified) {
		t.Errorf("processed %d, conditional deletes %v, want logs/a at %v", result.ObjectsProcessed, store.deleted, listed.LastModified)
	}
	wantExists(t, store, map[string]bool{"logs/a": false, "data/a": true})

	plain := plainStore{memory.New()}
	fill(t, plain, expire, "logs/a")
	result, err = applyTo(t, plain)
	wantNotSupported(t, err, "expire")
	if result == nil || result.ObjectsProcessed != 0 {
		t.Errorf("result = %+v, want no object processed", result)
	}
	wantExists(t, plain, map[string]bool{"logs/a": true})
}

// TestApplyPolicies_ReportsObjectsListedWithoutTime: an object under a policy
// that is listed without metadata stays, and the pass ends with an error that
// counts it. Objects with a time are judged all the same, and one under no
// policy is not counted.
func TestApplyPolicies_ReportsObjectsListedWithoutTime(t *testing.T) {
	store := newConditionalStore(t)
	fill(t, store, []common.LifecyclePolicy{
		{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
		{ID: "expire-all-logs", Prefix: "logs", Retention: 2, Action: "delete"},
	}, "logs/a", "logs/b", "other/a")

	result, err := applyTo(t, bareListing{conditionalStore: store})
	if !errors.Is(err, common.ErrNotSupported) || common.Classify(err) != common.CodeUnimplemented {
		t.Fatalf("error = %v, want common.ErrNotSupported", err)
	}
	if !strings.Contains(err.Error(), `"store"`) || !strings.HasSuffix(err.Error(), ": 2") {
		t.Errorf("error = %q, want it to name the backend and count 2 objects", err)
	}
	if result == nil || result.PoliciesCount != 2 || result.ObjectsProcessed != 0 || len(store.deleted) != 0 {
		t.Errorf("result = %+v, conditional deletes %v, want no object processed", result, store.deleted)
	}
	wantExists(t, store, map[string]bool{"logs/a": true, "logs/b": true, "other/a": true})

	result, err = applyTo(t, bareListing{conditionalStore: store, prefix: "logs/b"})
	if !errors.Is(err, common.ErrNotSupported) || !strings.HasSuffix(err.Error(), ": 1") {
		t.Errorf("error = %v, want common.ErrNotSupported and a count of 1 object", err)
	}
	if result == nil || result.ObjectsProcessed != 1 {
		t.Errorf("result = %+v, want one object processed", result)
	}
	wantExists(t, store, map[string]bool{"logs/a": false, "logs/b": true, "other/a": true})
}
