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

package memory

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// expireAll deletes every object that is older than a nanosecond.
var expireAll = common.LifecyclePolicy{ID: "expire", Retention: time.Nanosecond, Action: "delete"}

// hookedStore is a Memory that calls a hook before a listing or a delete.
type hookedStore struct {
	*Memory
	beforeList   func(call int)
	beforeDelete func()
	lists        int
}

func (h *hookedStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	h.lists++
	if h.beforeList != nil {
		h.beforeList(h.lists)
	}
	return h.Memory.ListWithOptions(ctx, opts)
}

func (h *hookedStore) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	if h.beforeDelete != nil {
		h.beforeDelete()
	}
	return h.Memory.DeleteIfUnmodified(ctx, key, lastModified)
}

// hidingStore hides that the store in it can tell the revisions of its policies.
type hidingStore struct {
	common.Storage
	deleter common.ConditionalDeleter
}

func (h *hidingStore) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	return h.deleter.DeleteIfUnmodified(ctx, key, lastModified)
}

// withdrawalStore returns a store with the objects a, b, c and the policy
// expireAll.
func withdrawalStore(t *testing.T) *hookedStore {
	t.Helper()
	m, ok := New().(*Memory)
	if !ok {
		t.Fatal("New() is not a *Memory")
	}
	for _, key := range []string{"a", "b", "c"} {
		if err := m.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.AddPolicy(expireAll); err != nil {
		t.Fatal(err)
	}
	return &hookedStore{Memory: m}
}

// applyOnce runs one manual pass that lists one object at a time.
func applyOnce(t *testing.T, storage common.Storage) (lifecycle.Result, error) {
	t.Helper()
	rules, err := lifecycle.ReadRules(storage)
	if err != nil {
		t.Fatal(err)
	}
	return lifecycle.Apply(t.Context(), storage, rules, lifecycle.Options{Backend: "memory", PageSize: 1})
}

// mustSucceed returns a function that fails the test when change does.
func mustSucceed(t *testing.T, change ...func() error) func() {
	t.Helper()
	return func() {
		for _, c := range change {
			if err := c(); err != nil {
				t.Error(err)
			}
		}
	}
}

// TestMemory_PassEndsWithItsPolicy: a manual pass deletes nothing more once its
// policy was removed, changed or added again, between two pages and between the
// look at the policy and the delete.
func TestMemory_PassEndsWithItsPolicy(t *testing.T) {
	longer := expireAll
	longer.Retention = time.Hour
	for _, tc := range []struct {
		name   string
		change func(m *Memory) []func() error
	}{
		{"removed", func(m *Memory) []func() error {
			return []func() error{func() error { return m.RemovePolicy(expireAll.ID) }}
		}},
		{"changed", func(m *Memory) []func() error {
			return []func() error{func() error { return m.AddPolicy(longer) }}
		}},
		{"added again", func(m *Memory) []func() error {
			return []func() error{
				func() error { return m.RemovePolicy(expireAll.ID) },
				func() error { return m.AddPolicy(expireAll) },
			}
		}},
	} {
		t.Run(tc.name+" between pages", func(t *testing.T) {
			store := withdrawalStore(t)
			change := mustSucceed(t, tc.change(store.Memory)...)
			store.beforeList = func(call int) {
				if call == 3 {
					change()
				}
			}
			result, err := applyOnce(t, store)
			if err != nil {
				t.Fatal(err)
			}
			if store.lists < 3 {
				t.Fatalf("the pass listed %d pages, want 3 or more", store.lists)
			}
			if result.ObjectsProcessed+store.Count() != 3 || store.Count() < 2 {
				t.Errorf("deleted %d, kept %d, want 2 or more of 3 kept", result.ObjectsProcessed, store.Count())
			}
		})
		t.Run(tc.name+" before the delete", func(t *testing.T) {
			store := withdrawalStore(t)
			store.beforeDelete = mustSucceed(t, tc.change(store.Memory)...)
			result, err := applyOnce(t, store)
			if err != nil {
				t.Fatal(err)
			}
			if result.ObjectsProcessed != 0 || store.Count() != 3 {
				t.Errorf("deleted %d, kept %d, want all 3 kept", result.ObjectsProcessed, store.Count())
			}
		})
	}
}

// TestMemory_PassOverHidingWrapper: a pass over a wrapper that hides the
// revisions deletes while an equal policy is held, and nothing after its removal.
func TestMemory_PassOverHidingWrapper(t *testing.T) {
	store := withdrawalStore(t)
	hiding := &hidingStore{Storage: store, deleter: store}
	store.beforeDelete = mustSucceed(t, func() error { return store.RemovePolicy(expireAll.ID) })
	if result, err := applyOnce(t, hiding); err != nil || result.ObjectsProcessed != 0 || store.Count() != 3 {
		t.Errorf("policy removed: deleted %d, kept %d, %v, want all 3 kept", result.ObjectsProcessed, store.Count(), err)
	}

	store.beforeDelete = nil
	if err := store.AddPolicy(expireAll); err != nil {
		t.Fatal(err)
	}
	if result, err := applyOnce(t, hiding); err != nil || result.ObjectsProcessed != 3 || store.Count() != 0 {
		t.Errorf("policy held: deleted %d, kept %d, %v, want all 3 deleted", result.ObjectsProcessed, store.Count(), err)
	}
}

// ownPolicies is a wrapper that keeps the policies itself.
type ownPolicies struct{ hidingStore }

func (*ownPolicies) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{expireAll}, nil
}

// TestMemory_PassByPoliciesOfWrapper: a pass acts by the policies a wrapper keeps
// itself, over a store that never had one.
func TestMemory_PassByPoliciesOfWrapper(t *testing.T) {
	store := New()
	if err := store.Put("a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	deleter, ok := store.(common.ConditionalDeleter)
	if !ok {
		t.Fatal("the store has no conditional delete")
	}
	result, err := applyOnce(t, &ownPolicies{hidingStore{Storage: store, deleter: deleter}})
	if err != nil || result.ObjectsProcessed != 1 {
		t.Errorf("deleted %d, %v, want 1", result.ObjectsProcessed, err)
	}
}

// givingStore is a wrapper that decides itself which policies it gives. It
// forwards to a hookedStore.
type givingStore struct {
	hidingStore
	policies []common.LifecyclePolicy
	err      error
}

func (g *givingStore) GetPolicies() ([]common.LifecyclePolicy, error) { return g.policies, g.err }

// givingMemory is a givingStore that tells the revisions of the store too.
type givingMemory struct {
	*Memory
	given *givingStore
}

func (g *givingMemory) GetPolicies() ([]common.LifecyclePolicy, error) { return g.given.GetPolicies() }

func (g *givingMemory) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	return g.given.DeleteIfUnmodified(ctx, key, lastModified)
}

// TestMemory_WrapperWithdrawsItsPolicy: a policy the wrapper no longer gives
// deletes nothing, also when that changes between the look at the policy and the
// delete, and whether the store in it holds an equal policy, never had one or
// tells its revisions. A wrapper that does not answer then ends the pass.
func TestMemory_WrapperWithdrawsItsPolicy(t *testing.T) {
	longer := expireAll
	longer.Retention = time.Hour
	refused := errors.New("no permission to read the policies")
	for name, tc := range map[string]struct {
		change  func(g *givingStore)
		deleted int
		want    error
	}{
		"kept":    {change: func(*givingStore) {}, deleted: 3},
		"removed": {change: func(g *givingStore) { g.policies = nil }},
		"changed": {change: func(g *givingStore) { g.policies = []common.LifecyclePolicy{longer} }},
		"refused": {change: func(g *givingStore) { g.err = refused }, want: refused},
	} {
		for _, kind := range []string{"never held", "held", "held with its revision"} {
			t.Run(name+", "+kind, func(t *testing.T) {
				store := withdrawalStore(t)
				if kind == "never held" {
					store.lifecycleManager = NewLifecycleManager()
				}
				given := &givingStore{
					hidingStore: hidingStore{Storage: store, deleter: store},
					policies:    []common.LifecyclePolicy{expireAll},
				}
				store.beforeDelete = func() { tc.change(given) }
				var pass common.Storage = given
				if kind == "held with its revision" {
					pass = &givingMemory{Memory: store.Memory, given: given}
				}
				result, err := applyOnce(t, pass)
				if !errors.Is(err, tc.want) || tc.want != nil && !errors.Is(err, lifecycle.ErrPolicyUnread) {
					t.Errorf("Apply = %v, want %v", err, tc.want)
				}
				if result.ObjectsProcessed != tc.deleted || store.Count() != 3-tc.deleted {
					t.Errorf("deleted %d, kept %d, want %d deleted", result.ObjectsProcessed, store.Count(), tc.deleted)
				}
			})
		}
	}
}

// TestMemory_PolicyChangeWaitsForDelete: the policy cannot change while a
// removal it authorized is under way.
func TestMemory_PolicyChangeWaitsForDelete(t *testing.T) {
	store := withdrawalStore(t)
	manager, ok := store.lifecycleManager.(*LifecycleManager)
	if !ok {
		t.Fatal("the store has another lifecycle manager")
	}
	holder := policyrev.Of[common.LifecyclePolicy](store)
	if holder == nil {
		t.Fatal("the store has no revision holder")
	}
	want, err := holder.Held(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held, err := holder.WhileHeld(t.Context(), want, func() {
		if manager.mutex.TryLock() {
			manager.mutex.Unlock()
			t.Error("the policies can change during the removal")
		}
	})
	if err != nil || !held {
		t.Errorf("WhileHeld = %v, %v, want true", held, err)
	}
}

// TestMemory_DeleteKeepsObjectWithoutPolicyRead: a delete of a pass whose
// context ends in the wait for the policies keeps the object.
func TestMemory_DeleteKeepsObjectWithoutPolicyRead(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		store := withdrawalStore(t)
		manager, ok := store.lifecycleManager.(*LifecycleManager)
		if !ok {
			t.Fatal("the store has another lifecycle manager")
		}
		var pass common.Storage = store
		if hidden {
			pass = &hidingStore{Storage: store, deleter: store}
		}
		rules, err := lifecycle.ReadRules(pass)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		store.beforeDelete = sync.OnceFunc(func() {
			manager.mutex.Lock()
			time.AfterFunc(20*time.Millisecond, cancel)
		})
		_, err = lifecycle.Apply(ctx, pass, rules, lifecycle.Options{Backend: "memory", PageSize: 10})
		manager.mutex.Unlock()
		cancel()
		if !errors.Is(err, lifecycle.ErrPolicyUnread) || !errors.Is(err, context.Canceled) {
			t.Errorf("hidden %v: Apply = %v, want ErrPolicyUnread and context.Canceled", hidden, err)
		}
		if store.Count() != 3 {
			t.Errorf("hidden %v: kept %d objects, want 3", hidden, store.Count())
		}
	}
}
