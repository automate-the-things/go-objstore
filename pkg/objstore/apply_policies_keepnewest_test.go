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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package objstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// setStore is a local store that calls listed after each page of a pass.
type setStore struct {
	*local.Local
	dir    string
	pages  int
	listed func(page *common.ListResult) error
}

func (s *setStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := s.Local.ListWithOptions(ctx, opts)
	if err != nil {
		return nil, err
	}
	s.pages++
	if s.listed != nil {
		if err := s.listed(page); err != nil {
			return nil, err
		}
	}
	return page, nil
}

// initSetStore makes a store with the policies the default backend. Its passes
// list three objects a page.
func initSetStore(t *testing.T, policies ...common.LifecyclePolicy) *setStore {
	t.Helper()
	old := applyPoliciesPageSize
	applyPoliciesPageSize = 3
	t.Cleanup(func() { applyPoliciesPageSize = old })
	dir := t.TempDir()
	store := &setStore{Local: openLocal(t, dir), dir: dir}
	t.Cleanup(store.Close)
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"s": store}, DefaultBackend: "s"}); err != nil {
		t.Fatal(err)
	}
	for _, policy := range policies {
		if err := AddPolicy("", policy); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// keepOne is a five-day policy that keeps one set under db/.
func keepOne() common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: "keep", Prefix: "db/", Retention: 5 * 24 * time.Hour, Action: "delete", KeepNewest: 1}
}

// put stores objects that are days old and returns their keys.
func (s *setStore) put(t *testing.T, days int, keys ...string) []string {
	t.Helper()
	when := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	for _, key := range keys {
		if err := s.Put(key, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(s.dir, key), when, when); err != nil {
			t.Fatal(err)
		}
		backdate(t, s.dir, key, &common.Metadata{Size: 3, LastModified: when})
	}
	return keys
}

// putSet stores a complete set of four objects.
func (s *setStore) putSet(t *testing.T, days int, name string) []string {
	t.Helper()
	dir := "db/" + name + "/"
	return s.put(t, days, dir+"_COMPLETE", dir+"a", dir+"m/deep", dir+"z")
}

func (s *setStore) requireKeys(t *testing.T, want ...string) {
	t.Helper()
	got, err := s.List("")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
}

func applySets(t *testing.T) (*ApplyPoliciesResult, error) {
	t.Helper()
	return ApplyPolicies(t.Context(), "", func(key, action string, err error) {
		t.Errorf("%s of %s failed: %v", action, key, err)
	})
}

func TestApplyPolicies_KeepsNewestSetsAcrossPages(t *testing.T) {
	store := initSetStore(t, keepOne())
	store.putSet(t, 9, "1")
	store.putSet(t, 8, "2")
	kept := slices.Concat(store.putSet(t, 7, "3"), store.put(t, 2, "db/4/a"), store.put(t, 20, "db/direct", "other"))

	result, err := applySets(t)
	if err != nil || result.ObjectsProcessed != 8 {
		t.Errorf("ApplyPolicies() = %+v, %v, want 8 objects processed", result, err)
	}
	if store.pages < 4 {
		t.Errorf("the pass listed %d pages, want sets that cross a page end", store.pages)
	}
	store.requireKeys(t, kept...)
}

// TestApplyPolicies_OtherPoliciesLeaveSets: an age policy and an archive policy
// on an outer prefix act on no object of a set.
func TestApplyPolicies_OtherPoliciesLeaveSets(t *testing.T) {
	destination := openLocal(t, t.TempDir())
	t.Cleanup(destination.Close)
	store := initSetStore(t, keepOne(),
		common.LifecyclePolicy{ID: "age", Retention: time.Hour, Action: "delete"},
		common.LifecyclePolicy{ID: "archive", Prefix: "db/", Retention: time.Hour, Action: "archive", Destination: destination})
	kept := slices.Concat(store.putSet(t, 2, "1"), store.putSet(t, 1, "2"), store.put(t, 1, "db/3/a"))
	store.put(t, 2, "other/old")

	if _, err := applySets(t); err != nil {
		t.Fatal(err)
	}
	store.requireKeys(t, kept...)
	if copied, err := destination.List(""); err != nil || len(copied) != 0 {
		t.Errorf("archived %q, %v, want nothing", copied, err)
	}
}

func TestApplyPolicies_FailedListingDeletesNothing(t *testing.T) {
	store := initSetStore(t, keepOne(), common.LifecyclePolicy{ID: "age", Prefix: "a/", Retention: time.Hour, Action: "delete"})
	old := slices.Concat(store.put(t, 9, "a/old"), store.putSet(t, 9, "1"))
	kept := store.putSet(t, 8, "2")
	failed := errors.New("listing failed")
	store.listed = func(page *common.ListResult) error {
		if !page.Truncated {
			return failed
		}
		return nil
	}
	if _, err := applySets(t); !errors.Is(err, failed) {
		t.Errorf("ApplyPolicies() = %v, want %v", err, failed)
	}
	store.requireKeys(t, slices.Concat(old, kept)...)

	store.listed = nil
	if _, err := applySets(t); err != nil {
		t.Fatal(err)
	}
	store.requireKeys(t, kept...)
}

func TestApplyPolicies_SetStopsAtChangedObject(t *testing.T) {
	store := initSetStore(t, keepOne())
	store.putSet(t, 9, "1")
	kept := store.putSet(t, 8, "2")
	other := openLocal(t, store.dir)
	t.Cleanup(other.Close)
	store.listed = func(page *common.ListResult) error {
		if page.Truncated {
			return nil
		}
		return other.Put("db/1/m/deep", strings.NewReader("new"))
	}
	result, err := applySets(t)
	if err != nil || result.ObjectsProcessed != 2 {
		t.Errorf("ApplyPolicies() = %+v, %v, want the marker and one object processed", result, err)
	}
	store.requireKeys(t, append(kept, "db/1/m/deep", "db/1/z")...)
}

// TestApplyPolicies_KeepNewestUnknownTime: an object without a modification time
// keeps every set of its policy. The pass says so and applies the other policies.
// TestApplyPolicies_DamagedSidecarKeepsSets: the listing shows an object with an
// unreadable metadata file, whose data file is newer than its set. The set must
// not count as the newest for that.
func TestApplyPolicies_DamagedSidecarKeepsSets(t *testing.T) {
	store := initSetStore(t, keepOne())
	all := slices.Concat(store.putSet(t, 9, "1"), store.putSet(t, 8, "2"))
	damaged := filepath.Join(store.dir, "db/1/a")
	if err := os.WriteFile(damaged+common.MetadataSuffix, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(damaged, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := applySets(t); err == nil || !strings.Contains(err.Error(), "db/1/a") {
		t.Errorf("ApplyPolicies() = %v, want an error that names the object", err)
	}
	store.requireKeys(t, all...)
}

func TestApplyPolicies_KeepNewestUnknownTime(t *testing.T) {
	store := initSetStore(t, keepOne(), common.LifecyclePolicy{ID: "age", Retention: time.Hour, Action: "delete"})
	all := slices.Concat(store.putSet(t, 9, "1"), store.putSet(t, 8, "2"))
	store.put(t, 2, "other/old")
	store.listed = func(page *common.ListResult) error {
		for _, obj := range page.Objects {
			if obj.Key == "db/1/z" {
				obj.Metadata = nil
			}
		}
		return nil
	}
	if _, err := applySets(t); err == nil || !strings.Contains(err.Error(), "db/1/z") {
		t.Errorf("ApplyPolicies() = %v, want an error that names the object", err)
	}
	store.requireKeys(t, all...)
}
