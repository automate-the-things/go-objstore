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

package common

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/policyrev"
)

// nopArchiver is a destination that takes everything.
type nopArchiver struct{ Archiver }

// TestPersistentLifecycleManager_DropsForeignRemovals: a destination goes when
// another process removed its policy or added it again, and stays when not.
func TestPersistentLifecycleManager_DropsForeignRemovals(t *testing.T) {
	archive := func(id string) LifecyclePolicy {
		return LifecyclePolicy{ID: id, Action: "archive", Retention: time.Hour, Destination: nopArchiver{}}
	}
	for name, read := range map[string]func(lm *PersistentLifecycleManager) error{
		"GetPolicies":      func(lm *PersistentLifecycleManager) error { _, err := lm.GetPolicies(); return err },
		"EnforcedPolicies": func(lm *PersistentLifecycleManager) error { _, err := lm.EnforcedPolicies(); return err },
		"AddPolicy":        func(lm *PersistentLifecycleManager) error { return lm.AddPolicy(deletePolicy("new")) },
		"a pass": func(lm *PersistentLifecycleManager) error {
			_, err := policyrev.Of[LifecyclePolicy](lm).Held(context.Background())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			shared, locks := newMockFileSystem(), &policyLocks{}
			lm := mustManager(t, &lockingFS{mockFileSystem: shared, locks: locks})
			other := mustManager(t, &lockingFS{mockFileSystem: shared, locks: locks})
			for _, id := range []string{"removed", "again", "kept"} {
				if err := lm.AddPolicy(archive(id)); err != nil {
					t.Fatal(err)
				}
			}
			if err := errors.Join(other.RemovePolicy("removed"), other.AddPolicy(archive("again"))); err != nil {
				t.Fatal(err)
			}
			if err := read(lm); err != nil {
				t.Fatal(err)
			}
			if _, kept := lm.registered["kept"]; !kept || len(lm.registered) != 1 {
				t.Errorf("registered = %v, want only %q", lm.registered, "kept")
			}
		})
	}
}

// TestPersistentHolder_WaitIsBounded: a pass does not wait for the manager's
// mutex, or for the lock of another process, past its context or the limit.
func TestPersistentHolder_WaitIsBounded(t *testing.T) {
	old := policyLockWait
	policyLockWait = 50 * time.Millisecond
	t.Cleanup(func() { policyLockWait = old })
	for name, lock := range map[string]func(lm *PersistentLifecycleManager, locks *policyLocks) (unlock func()){
		"mutex": func(lm *PersistentLifecycleManager, _ *policyLocks) func() {
			lm.mutex.Lock()
			return lm.mutex.Unlock
		},
		"policy file": func(_ *PersistentLifecycleManager, locks *policyLocks) func() {
			locks.mutex.Lock()
			return locks.mutex.Unlock
		},
	} {
		t.Run(name, func(t *testing.T) {
			locks := &policyLocks{}
			lm := mustManager(t, &lockingFS{mockFileSystem: newMockFileSystem(), locks: locks})
			holder := policyrev.Of[LifecyclePolicy](lm)
			unlock := lock(lm, locks)
			if _, err := holder.WhileHeld(t.Context(), nil, func([]policyrev.Held[LifecyclePolicy]) { t.Error("acted without the lock") }); !errors.Is(err, ErrUnavailable) {
				t.Errorf("WhileHeld() = %v, want ErrUnavailable", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := holder.Held(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("Held() = %v, want context.Canceled", err)
			}
			unlock()
			// The lock an ended wait still got is free again.
			if held, err := holder.WhileHeld(t.Context(), nil, func([]policyrev.Held[LifecyclePolicy]) {}); err != nil || !held {
				t.Errorf("WhileHeld() after the unlock = %v, %v", held, err)
			}
		})
	}
}
