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

package objstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// pagedStore records the order in which a pass lists pages and deletes
// objects. From listing stallAt on, when set, every page repeats one token.
type pagedStore struct {
	common.Storage
	events  []string
	lists   int
	stallAt int
}

func (p *pagedStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	p.lists++
	p.events = append(p.events, "list")
	page, err := p.Storage.ListWithOptions(ctx, opts)
	if err == nil && p.stallAt > 0 && p.lists >= p.stallAt {
		page.Truncated, page.NextToken = true, opts.ContinueFrom
	}
	return page, err
}

func (p *pagedStore) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	cd, ok := p.Storage.(common.ConditionalDeleter)
	if !ok {
		return errors.ErrUnsupported
	}
	err := cd.DeleteIfUnmodified(ctx, key, lastModified)
	if err == nil {
		p.events = append(p.events, key)
	}
	return err
}

// pagedPass runs a pass with pages of three objects over store.
func pagedPass(t *testing.T, store *pagedStore) (*ApplyPoliciesResult, error) {
	t.Helper()
	old := applyPoliciesPageSize
	applyPoliciesPageSize = 3
	t.Cleanup(func() { applyPoliciesPageSize = old })
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"s": store}, DefaultBackend: "s"}); err != nil {
		t.Fatal(err)
	}
	return ApplyPolicies(context.Background(), "", func(key, action string, err error) {
		t.Errorf("%s of %s failed: %v", action, key, err)
	})
}

// fillPaged puts eleven objects in store: keep/0 to keep/3, which no policy
// matches, and logs/0 to logs/6, which two overlapping policies match.
func fillPaged(t *testing.T, store common.Storage) {
	t.Helper()
	for i := range 11 {
		key := fmt.Sprintf("keep/%d", i)
		if i > 3 {
			key = fmt.Sprintf("logs/%d", i-4)
		}
		if err := store.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	for _, policy := range []common.LifecyclePolicy{
		{ID: "all-logs", Prefix: "logs/", Retention: 1, Action: "delete"},
		{ID: "logs-again", Prefix: "log", Retention: 1, Action: "delete"},
	} {
		if err := store.AddPolicy(policy); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(10 * time.Millisecond)
}

// TestApplyPolicies_ActsPageByPage: a pass deletes the matches of a page before
// it lists the next one, and handles every object of a store of several pages
// once. The object the continuation token names waits for the next page, since
// the memory store starts again from the first object when that key is gone.
func TestApplyPolicies_ActsPageByPage(t *testing.T) {
	for name, inner := range map[string]common.Storage{
		"local":  openLocal(t, t.TempDir()),
		"memory": memory.New(),
	} {
		t.Run(name, func(t *testing.T) {
			if name == "local" {
				needsStoreLock(t)
			}
			fillPaged(t, inner)
			store := &pagedStore{Storage: inner}
			result, err := pagedPass(t, store)
			if err != nil {
				t.Fatal(err)
			}
			if result.PoliciesCount != 2 || result.ObjectsProcessed != 7 {
				t.Errorf("result = %+v, want 2 policies and 7 objects processed", *result)
			}
			want := []string{
				"list", // keep/0 to keep/2
				"list", "logs/0",
				"list", "logs/1", "logs/2", "logs/3",
				"list", "logs/4", "logs/5", "logs/6",
			}
			// The second page ends with logs/1 and the third with logs/4.
			if !slices.Equal(store.events, want) {
				t.Errorf("events = %v, want %v", store.events, want)
			}
			left, err := inner.ListWithOptions(context.Background(), &common.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var keys []string
			for _, obj := range left.Objects {
				keys = append(keys, obj.Key)
			}
			if !slices.Equal(keys, []string{"keep/0", "keep/1", "keep/2", "keep/3"}) {
				t.Errorf("objects left = %v, want the four under keep/", keys)
			}
		})
	}
}

// TestApplyPolicies_StalledListingKeepsCounts: a listing that stalls on a later
// page returns ErrListingStalled with what the earlier pages came to, and the
// page that stalled is not acted on.
func TestApplyPolicies_StalledListingKeepsCounts(t *testing.T) {
	needsStoreLock(t)
	inner := openLocal(t, t.TempDir())
	fillPaged(t, inner)
	store := &pagedStore{Storage: inner, stallAt: 3}
	result, err := pagedPass(t, store)
	if !errors.Is(err, lifecycle.ErrListingStalled) {
		t.Fatalf("error = %v, want ErrListingStalled", err)
	}
	if result == nil || result.ObjectsProcessed != 1 {
		t.Errorf("result = %+v, want the one object of the second page", result)
	}
	if want := []string{"list", "list", "logs/0", "list"}; !slices.Equal(store.events, want) {
		t.Errorf("events = %v, want %v", store.events, want)
	}
}
