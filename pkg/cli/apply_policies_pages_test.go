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
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// lowerPageSize makes the local pass list n objects a page during the test.
func lowerPageSize(t *testing.T, n int) {
	t.Helper()
	old := localPoliciesPageSize
	localPoliciesPageSize = n
	t.Cleanup(func() { localPoliciesPageSize = old })
}

func archivePolicy(id, prefix string) common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: id, Prefix: prefix, Retention: time.Hour, Action: "archive", Destination: &mockArchiver{}}
}

// TestApplyPoliciesCommand_LocalEveryPage: expired objects on every page of a
// local store's listing are all deleted.
func TestApplyPoliciesCommand_LocalEveryPage(t *testing.T) {
	lowerPageSize(t, 3)
	dir := t.TempDir()
	store, ok := local.New().(*local.Local)
	if !ok {
		t.Fatal("local.New() is not a *local.Local")
	}
	if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if err := store.Put(fmt.Sprintf("logs/%d/%02d", i%2, i), strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: 1, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)

	ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal, BackendPath: dir}}
	out, err := printedBy(t, ctx.ApplyPoliciesCommand)
	if err != nil || out != "" {
		t.Errorf("error = %v, printed %q, want neither", err, out)
	}
	left, err := store.List("logs/")
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("objects left: %q, want none", left)
	}
}

// TestApplyLocalPolicies_TwoPoliciesOverPages: each of two policies acts once on
// each of its objects on every page, the pass keeps the object a token names
// until the listing has resumed, and an object that is not due stays.
func TestApplyLocalPolicies_TwoPoliciesOverPages(t *testing.T) {
	lowerPageSize(t, 2)
	store := newPagedStore(t, "a/1.log", "a/2.log", "a/3.log", "b/1", "b/2", "b/3", "c/1", "a/4.new")
	store.metadata["a/4.new"].LastModified = time.Now()
	out, err := printedBy(t, func() error {
		return store.command().applyPolicies([]common.LifecyclePolicy{
			archivePolicy("keep-copy", "b/"), deletePolicy("expire", "a/"),
		})
	})
	if err != nil || out != "" {
		t.Errorf("error = %v, printed %q, want neither", err, out)
	}
	if want := []string{"b/1", "b/2", "b/3"}; !slices.Equal(store.archived, want) {
		t.Errorf("archived %q, want %q", store.archived, want)
	}
	if got, want := store.keys(), []string{"a/4.new", "b/1", "b/2", "b/3", "c/1"}; !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
	if store.pages != 4 {
		t.Errorf("%d pages listed, want 4", store.pages)
	}
}

// TestApplyLocalPolicies_ListingStalled: a truncated page without a new token
// ends the pass with ErrListingStalled, and that page is not acted on.
func TestApplyLocalPolicies_ListingStalled(t *testing.T) {
	for name, tt := range map[string]struct {
		stalledPage int
		token       string
		left        []string
	}{
		"no token on the first page": {1, "", []string{"a", "b", "c", "d", "e", "f"}},
		"no token on a later page":   {2, "", []string{"b", "c", "d", "e", "f"}},
		"a used token":               {2, "b", []string{"b", "c", "d", "e", "f"}},
	} {
		t.Run(name, func(t *testing.T) {
			lowerPageSize(t, 2)
			store := newPagedStore(t, "a", "b", "c", "d", "e", "f")
			store.listed = func(page int, r *common.ListResult) error {
				if page == tt.stalledPage {
					r.NextToken = tt.token
				}
				return nil
			}
			err := store.command().applyPolicies([]common.LifecyclePolicy{deletePolicy("expire", "")})
			if !errors.Is(err, lifecycle.ErrListingStalled) {
				t.Errorf("error = %v, want ErrListingStalled", err)
			}
			if got := store.keys(); !slices.Equal(got, tt.left) {
				t.Errorf("objects left: %q, want %q", got, tt.left)
			}
			if store.pages != tt.stalledPage {
				t.Errorf("%d pages listed, want %d", store.pages, tt.stalledPage)
			}
		})
	}
}

// TestApplyLocalPolicies_EndedOnFirstPage: a policy whose action is not
// supported is tried once, on the first page, and named once. The other policy
// acts on every page.
func TestApplyLocalPolicies_EndedOnFirstPage(t *testing.T) {
	lowerPageSize(t, 2)
	store := newPagedStore(t, "a", "b", "c", "d", "e")
	store.archiveErr = common.ErrNotSupported
	err := store.command().applyPolicies([]common.LifecyclePolicy{
		archivePolicy("keep-copy", ""), deletePolicy("expire", ""),
	})
	if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), `["keep-copy"]`) {
		t.Errorf("error = %v, want ErrNotSupported naming the archive policy once", err)
	}
	if want := []string{"a"}; !slices.Equal(store.archived, want) {
		t.Errorf("archives tried: %q, want %q", store.archived, want)
	}
	if got := store.keys(); len(got) != 0 {
		t.Errorf("objects left: %q, want none", got)
	}
}

// TestApplyLocalPolicies_LaterPageFails: an error of a later listing is returned
// together with the policy that ended before it.
func TestApplyLocalPolicies_LaterPageFails(t *testing.T) {
	lowerPageSize(t, 2)
	store := newPagedStore(t, "a", "b", "c")
	store.archiveErr = common.ErrNotSupported
	listErr := errors.New("disk gone")
	store.listed = func(page int, _ *common.ListResult) error {
		if page == 2 {
			return listErr
		}
		return nil
	}
	err := store.command().applyPolicies([]common.LifecyclePolicy{
		archivePolicy("keep-copy", ""), deletePolicy("expire", ""),
	})
	if !errors.Is(err, listErr) || !strings.Contains(err.Error(), `["keep-copy"]`) {
		t.Errorf("error = %v, want the listing error and the archive policy", err)
	}
}

// removedPolicyStore answers that a policy is gone the first time it is looked
// up and holds it again afterwards.
type removedPolicyStore struct {
	*pagedStore
	lookups map[string]int
	removed string
}

func (s *removedPolicyStore) CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error) {
	s.lookups[policy.ID]++
	if policy.ID == s.removed && s.lookups[policy.ID] == 1 {
		return common.LifecyclePolicy{}, false, nil
	}
	return *policy, true, nil
}

// TestApplyLocalPolicies_RemovedPolicyStaysRemoved: a policy removed while the
// first page is acted on does nothing on later pages, also when a policy with
// its ID is there again. The other policy acts on every page.
func TestApplyLocalPolicies_RemovedPolicyStaysRemoved(t *testing.T) {
	lowerPageSize(t, 2)
	store := &removedPolicyStore{
		pagedStore: newPagedStore(t, "a/1", "a/2", "b/1", "a/3", "b/2", "b/3"),
		lookups:    make(map[string]int),
		removed:    "removed",
	}
	ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal}}
	if err := ctx.applyPolicies([]common.LifecyclePolicy{
		deletePolicy("removed", "a/"), deletePolicy("expire", "b/"),
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := store.keys(), []string{"a/1", "a/2", "a/3"}; !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
	if store.lookups["removed"] != 1 {
		t.Errorf("the removed policy was looked up %d times, want once", store.lookups["removed"])
	}
}
