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

package local

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// addAgain removes the policy and adds an equal one, as another process does.
func addAgain(t *testing.T, other *Local) {
	t.Helper()
	if err := other.RemovePolicy("expire-logs"); err != nil {
		t.Error(err)
	}
	if err := other.AddPolicy(expireLogs()); err != nil {
		t.Error(err)
	}
}

// changedBetweenPages runs change before the listing of the second page.
type changedBetweenPages struct {
	*Local
	change func()
	pages  int
}

func (c *changedBetweenPages) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	if c.pages++; c.pages == 2 {
		c.change()
	}
	return c.Local.ListWithOptions(ctx, opts)
}

// applyPages runs a manual pass with one object a page.
func applyPages(ctx context.Context, t *testing.T, storage common.Storage) error {
	t.Helper()
	rules, err := lifecycle.ReadRules(storage)
	if err != nil {
		t.Fatal(err)
	}
	_, err = lifecycle.Apply(ctx, storage, rules, lifecycle.Options{Backend: "local", PageSize: 1})
	return err
}

// TestLifecycle_EqualPolicyAddedBetweenPages: another process removes the
// policy and adds an equal one between two pages. The objects left stay.
func TestLifecycle_EqualPolicyAddedBetweenPages(t *testing.T) {
	for name, wrap := range map[string]func(common.Storage) common.Storage{
		"plain":     func(s common.Storage) common.Storage { return s },
		"encrypted": func(s common.Storage) common.Storage { return common.NewEncryptedStorage(s, rotatedFactory("first")) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l, other := persistentStore(t, dir), persistentStore(t, dir)
			for _, key := range []string{"logs/a", "logs/b", "logs/c"} {
				putOldObject(t, l, key)
			}
			mustAddPolicy(t, l, expireLogs())
			store := &changedBetweenPages{Local: l, change: func() { addAgain(t, other) }}
			if err := applyPages(t.Context(), t, wrap(store)); err != nil {
				t.Errorf("Apply = %v", err)
			}
			if store.pages < 2 {
				t.Fatal("the pass read one page only")
			}
			requireSource(t, l, "logs/c", true)
			if err := applyPages(t.Context(), t, wrap(l)); err != nil {
				t.Errorf("the next Apply = %v", err)
			}
			requireSource(t, l, "logs/c", false)
		})
	}
}

// TestLifecycle_EqualPolicyAddedBeforeFirstLookup: the same change after the
// scheduled pass listed the policies and before it looks up its first object.
func TestLifecycle_EqualPolicyAddedBeforeFirstLookup(t *testing.T) {
	for name, open := range map[string]func(t *testing.T) (l, other *Local){
		"policy file": func(t *testing.T) (*Local, *Local) {
			dir := t.TempDir()
			return persistentStore(t, dir), persistentStore(t, dir)
		},
		"in memory": func(t *testing.T) (*Local, *Local) {
			l := persistentStore(t, t.TempDir())
			l.lifecycleManager = NewLifecycleManager()
			return l, l
		},
	} {
		t.Run(name, func(t *testing.T) {
			l, other := open(t)
			putOldObject(t, l, "logs/a")
			mustAddPolicy(t, l, expireLogs())
			judged := false
			l.afterJudge = func(string) {
				judged = true
				addAgain(t, other)
			}
			l.processLifecycle(t.Context())
			if !judged {
				t.Fatal("the pass judged no object")
			}
			requireSource(t, l, "logs/a", true)
			l.afterJudge = nil
			l.processLifecycle(t.Context())
			requireSource(t, l, "logs/a", false)
		})
	}
}

// hiddenStore keeps the store in a field, so a pass finds no revisions.
type hiddenStore struct {
	common.Storage
	local  *Local
	change func()
}

func (h *hiddenStore) CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error) {
	h.change()
	return h.local.CurrentPolicy(policy)
}

func (h *hiddenStore) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	return h.local.DeleteIfUnmodified(ctx, key, lastModified)
}

// TestLifecycle_WrapperWithoutRevisions: a pass over a wrapper that hides the
// store looks the policy up without its revision. A removed policy ends, and an
// equal one added again counts as the same.
func TestLifecycle_WrapperWithoutRevisions(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, other *Local)
		stays  bool
	}{
		"removed":     {change: func(_ *testing.T, other *Local) { _ = other.RemovePolicy("expire-logs") }, stays: true},
		"added again": {change: addAgain},
	} {
		t.Run(name, func(t *testing.T) {
			l := persistentStore(t, t.TempDir())
			putOldObject(t, l, "logs/a")
			mustAddPolicy(t, l, expireLogs())
			store := &hiddenStore{Storage: l, local: l, change: func() { tc.change(t, l) }}
			if policyrev.Of[common.LifecyclePolicy](store) != nil {
				t.Fatal("the wrapper tells revisions")
			}
			if err := applyPages(t.Context(), t, store); err != nil {
				t.Errorf("Apply = %v", err)
			}
			requireSource(t, l, "logs/a", tc.stays)
		})
	}
}

// TestLifecycle_PolicyLockWaitEndsWithContext: another process locks the policy
// file while a pass has the store lock. The pass ends with its context, the
// object stays, and the store is free for other writers.
func TestLifecycle_PolicyLockWaitEndsWithContext(t *testing.T) {
	for name, pass := range map[string]func(ctx context.Context, t *testing.T, l *Local){
		"scheduled": func(ctx context.Context, _ *testing.T, l *Local) { l.processLifecycle(ctx) },
		"manual": func(ctx context.Context, t *testing.T, l *Local) {
			if err := applyPages(ctx, t, l); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Apply = %v, want DeadlineExceeded", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := persistentStore(t, dir)
			putOldObject(t, l, "logs/a")
			mustAddPolicy(t, l, expireLogs())
			root, err := l.fsRoot()
			if err != nil {
				t.Fatal(err)
			}
			policies := &localFileSystem{root: root, pruneMu: &l.pruneMu}
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			waited := beforeExclusiveLock(t, func() {
				release, err := policies.LockPolicyFile(policyLockName(common.LifecyclePolicyFile))
				if err != nil {
					t.Error(err)
					return
				}
				// A wait that does not end with ctx gets the lock then.
				timer := time.AfterFunc(2*time.Second, release)
				t.Cleanup(func() {
					if timer.Stop() {
						release()
					}
				})
			})
			start := time.Now()
			pass(ctx, t, l)
			if !waited() {
				t.Fatal("the pass did not ask for the store lock")
			}
			if took := time.Since(start); took > 1500*time.Millisecond {
				t.Errorf("the pass took %v", took)
			}
			requireSource(t, l, "logs/a", true)
			if err := l.PutWithContext(t.Context(), "other", strings.NewReader("x")); err != nil {
				t.Errorf("Put after the pass = %v", err)
			}
		})
	}
}

// cancelledHolder is a manager whose lock comes after the context has ended.
type cancelledHolder struct {
	*LifecycleManager
	cancel func()
}

func (h *cancelledHolder) revisionHolder() policyrev.Holder[common.LifecyclePolicy] { return h }

func (h *cancelledHolder) Held(ctx context.Context) ([]lifecycle.Held, error) {
	return memoryHolder{h.LifecycleManager}.Held(ctx)
}

func (h *cancelledHolder) WhileHeld(_ context.Context, _ []lifecycle.Held, act func([]lifecycle.Held)) (bool, error) {
	h.cancel()
	act(nil)
	return true, nil
}

// TestWhileHeld_CancelledUnderLock: a context that ends just before the lock is
// had removes nothing.
func TestWhileHeld_CancelledUnderLock(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	manager := &cancelledHolder{LifecycleManager: NewLifecycleManager(), cancel: cancel}
	removed := false
	err := whileHeld(ctx, manager, []lifecycle.Held{{}}, func([]lifecycle.Held) error { removed = true; return nil })
	if !errors.Is(err, context.Canceled) || removed {
		t.Errorf("whileHeld() = %v, removed %v, want context.Canceled and nothing removed", err, removed)
	}
}
