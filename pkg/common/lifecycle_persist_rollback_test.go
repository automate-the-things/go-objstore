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
	"errors"
	"slices"
	"testing"
	"time"
)

// TestPersistentLifecycleManager_FailedSaveLeavesPoliciesUnchanged: a policy
// change that fails to persist leaves the live policies as they were, so the
// scheduled pass never runs a rule that is not on disk and never drops one
// that still is.
func TestPersistentLifecycleManager_FailedSaveLeavesPoliciesUnchanged(t *testing.T) {
	inner := newMockFileSystem()
	lm, err := NewPersistentLifecycleManager(inner, "policies.json")
	if err != nil {
		t.Fatal(err)
	}
	orig := LifecyclePolicy{ID: "p1", Prefix: "logs/", Action: "delete", Retention: time.Hour}
	if err := lm.AddPolicy(orig); err != nil {
		t.Fatal(err)
	}

	lm.fs = &renameErrFS{inner: inner}

	// A new policy that fails to persist is not live.
	if err := lm.AddPolicy(LifecyclePolicy{ID: "p2", Action: "delete", Retention: time.Second}); !errors.Is(err, errFS) {
		t.Fatalf("AddPolicy(p2) error = %v, want errFS", err)
	}
	// A replacement that fails to persist keeps the previous version.
	if err := lm.AddPolicy(LifecyclePolicy{ID: "p1", Prefix: "", Action: "delete", Retention: time.Second}); !errors.Is(err, errFS) {
		t.Fatalf("AddPolicy(p1 replacement) error = %v, want errFS", err)
	}
	// A removal that fails to persist keeps the policy.
	if err := lm.RemovePolicy("p1"); !errors.Is(err, errFS) {
		t.Fatalf("RemovePolicy(p1) error = %v, want errFS", err)
	}

	policies, err := lm.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(policies) != 1 || policies[0] != orig {
		t.Fatalf("policies after failed saves = %+v, want only %+v", policies, orig)
	}
}

// renamedErrFS is a FileSystem whose Rename replaces the file and then
// reports an error, as a directory that does not sync does.
type renamedErrFS struct {
	renameErrFS
}

func (r *renamedErrFS) Rename(src, dst string) error {
	if err := r.inner.Rename(src, dst); err != nil {
		return err
	}
	return errFS
}

// TestPersistentLifecycleManager_FailureAfterRenameRestoresFile: a save that
// fails once the new file is in place puts the previous one back, so neither
// this manager nor a later one runs a change that was reported as failed.
func TestPersistentLifecycleManager_FailureAfterRenameRestoresFile(t *testing.T) {
	inner := newMockFileSystem()
	broken := &renamedErrFS{renameErrFS{inner: inner}}
	lm, err := NewPersistentLifecycleManager(broken, "policies.json")
	if err != nil {
		t.Fatal(err)
	}
	require := func(step string, want ...LifecyclePolicy) {
		t.Helper()
		later, err := NewPersistentLifecycleManager(inner, "policies.json")
		if err != nil {
			t.Fatal(err)
		}
		for name, m := range map[string]*PersistentLifecycleManager{"this": lm, "a later": later} {
			if got, err := m.GetPolicies(); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s: %s manager has the policies %+v, %v; want %+v", step, name, got, err, want)
			}
		}
	}

	orig := LifecyclePolicy{ID: "p1", Prefix: "logs/", Action: "delete", Retention: time.Hour}
	if err := lm.AddPolicy(orig); !errors.Is(err, errFS) {
		t.Fatalf("first AddPolicy(p1) error = %v, want errFS", err)
	}
	require("first add")

	lm.fs = inner
	if err := lm.AddPolicy(orig); err != nil {
		t.Fatal(err)
	}
	lm.fs = broken
	if err := lm.AddPolicy(LifecyclePolicy{ID: "p2", Action: "delete", Retention: time.Second}); !errors.Is(err, errFS) {
		t.Fatalf("AddPolicy(p2) error = %v, want errFS", err)
	}
	require("second add", orig)
	if err := lm.RemovePolicy("p1"); !errors.Is(err, errFS) {
		t.Fatalf("RemovePolicy(p1) error = %v, want errFS", err)
	}
	require("removal", orig)
}

// removedErrFS is a renamedErrFS whose Remove removes the file and then reports
// an error, as a directory that does not sync does.
type removedErrFS struct {
	renamedErrFS
}

var errRemoveNotSynced = errors.New("removal not synced")

func (r *removedErrFS) Remove(name string) error {
	if err := r.inner.Remove(name); err != nil {
		return err
	}
	return errRemoveNotSynced
}

// TestPersistentLifecycleManager_RollbackNotDurable: a failed save says so when
// the previous policies are back but may not survive a crash.
func TestPersistentLifecycleManager_RollbackNotDurable(t *testing.T) {
	inner := newMockFileSystem()
	lm, err := NewPersistentLifecycleManager(&removedErrFS{renamedErrFS{renameErrFS{inner: inner}}}, "policies.json")
	if err != nil {
		t.Fatal(err)
	}
	policy := LifecyclePolicy{ID: "p1", Prefix: "logs/", Action: "delete", Retention: time.Hour}
	err = lm.AddPolicy(policy)
	if !errors.Is(err, errFS) || !errors.Is(err, errRemoveNotSynced) || !errors.Is(err, errPolicyWriteNotUndone) {
		t.Errorf("first AddPolicy error = %v, want the failed save and the rollback that did not sync", err)
	}

	lm.fs = inner
	if err := lm.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	lm.fs = &renamedErrFS{renameErrFS{inner: inner}}
	if err := lm.RemovePolicy("p1"); !errors.Is(err, errFS) || !errors.Is(err, errPolicyWriteNotUndone) {
		t.Errorf("RemovePolicy error = %v, want the failed save and the rollback that did not sync", err)
	}
	if got, err := lm.GetPolicies(); err != nil || !slices.Equal(got, []LifecyclePolicy{policy}) {
		t.Errorf("policies = %+v, %v; want %+v", got, err, policy)
	}
}
