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
	"os"
	"slices"
	"testing"
	"time"
)

// lockingAdaptableFS is a mockAdaptableFS with a lock for the policy file.
// staging is called when a save opens its staging file.
type lockingAdaptableFS struct {
	*mockAdaptableFS
	lock    chan struct{}
	staging func()
}

func (l *lockingAdaptableFS) OpenFile(name string, flag int, perm os.FileMode) (any, error) {
	if flag&os.O_CREATE != 0 && l.staging != nil {
		l.staging()
	}
	return l.mockAdaptableFS.OpenFile(name, flag, perm)
}

func (l *lockingAdaptableFS) LockPolicyFile(string) (func(), error) {
	l.lock <- struct{}{}
	return func() { <-l.lock }, nil
}

// contextAdaptableFS is a lockingAdaptableFS whose wait for the lock can end.
type contextAdaptableFS struct{ *lockingAdaptableFS }

func (c contextAdaptableFS) LockPolicyFileContext(ctx context.Context, _ string) (func(), error) {
	select {
	case c.lock <- struct{}{}:
		return func() { <-c.lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestNewFileSystemAdapter_ManagersShareTheLock: a second manager, over an
// adapter of its own, adds a policy while the first one saves. Both policies are
// in the file afterwards.
func TestNewFileSystemAdapter_ManagersShareTheLock(t *testing.T) {
	files := &lockingAdaptableFS{
		mockAdaptableFS: &mockAdaptableFS{mockFileSystem: newMockFileSystem()},
		lock:            make(chan struct{}, 1),
	}
	managers := make([]*PersistentLifecycleManager, 2)
	for i, adapter := range []FileSystem{NewFileSystemAdapter(files), NewFileSystemAdapter(contextAdaptableFS{files})} {
		var err error
		if managers[i], err = NewPersistentLifecycleManager(adapter, "policies.json"); err != nil {
			t.Fatal(err)
		}
	}
	policy := func(id string) LifecyclePolicy {
		return LifecyclePolicy{ID: id, Prefix: id, Action: "delete", Retention: time.Hour}
	}
	second := make(chan error, 1)
	files.staging = func() {
		files.staging = nil
		done := make(chan struct{})
		go func() {
			defer close(done)
			second <- managers[1].AddPolicy(policy("second"))
		}()
		select {
		case <-done:
		case <-time.After(50 * time.Millisecond): // it waits for the lock
		}
	}
	if err := managers[0].AddPolicy(policy("first")); err != nil {
		t.Errorf("first AddPolicy = %v", err)
	}
	if err := <-second; err != nil {
		t.Errorf("second AddPolicy = %v", err)
	}
	got, err := managers[0].GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range got {
		ids = append(ids, got[i].ID)
	}
	slices.Sort(ids)
	if want := []string{"first", "second"}; !slices.Equal(ids, want) {
		t.Errorf("the file holds the policies %v, want %v", ids, want)
	}
}

// TestNewFileSystemAdapter_ForwardsOnlyTheLockThereIs: the adapter has the lock
// calls of the file system it wraps, and no others.
func TestNewFileSystemAdapter_ForwardsOnlyTheLockThereIs(t *testing.T) {
	plain := &mockAdaptableFS{mockFileSystem: newMockFileSystem()}
	locking := &lockingAdaptableFS{mockAdaptableFS: plain, lock: make(chan struct{}, 1)}
	for name, tc := range map[string]struct {
		adapter             FileSystem
		locks, withDeadline bool
	}{
		"none":         {adapter: NewFileSystemAdapter(plain)},
		"lock":         {adapter: NewFileSystemAdapter(locking), locks: true},
		"with context": {adapter: NewFileSystemAdapter(contextAdaptableFS{locking}), locks: true, withDeadline: true},
	} {
		if _, ok := tc.adapter.(policyLockFileSystem); ok != tc.locks {
			t.Errorf("%s: the adapter has LockPolicyFile: %v, want %v", name, ok, tc.locks)
		}
		if _, ok := tc.adapter.(interface {
			LockPolicyFileContext(ctx context.Context, name string) (func(), error)
		}); ok != tc.withDeadline {
			t.Errorf("%s: the adapter has LockPolicyFileContext: %v, want %v", name, ok, tc.withDeadline)
		}
	}
}

// unreadableAfterRenameFS is a renamedErrFS that cannot open the policy file to
// read it once Rename failed. With stuck set no later staging works either.
type unreadableAfterRenameFS struct {
	renamedErrFS
	renamed, stuck bool
}

var errUnreadable = errors.New("policy file unreadable")

func (u *unreadableAfterRenameFS) OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
	if u.renamed && (flag&os.O_CREATE == 0 || u.stuck) {
		return nil, errUnreadable
	}
	return u.inner.OpenFile(name, flag, perm)
}

func (u *unreadableAfterRenameFS) Rename(src, dst string) error {
	if u.renamed {
		return u.inner.Rename(src, dst)
	}
	u.renamed = true
	return u.renamedErrFS.Rename(src, dst)
}

// TestPersistentLifecycleManager_UnreadableAfterFailedSave: a save fails after
// it replaced the file, and the file cannot be read then. The previous policies
// go back, or the error says that they may not be there.
func TestPersistentLifecycleManager_UnreadableAfterFailedSave(t *testing.T) {
	kept := LifecyclePolicy{ID: "kept", Prefix: "logs/", Action: "delete", Retention: time.Hour}
	for name, stuck := range map[string]bool{"rolled back": false, "rollback fails": true} {
		t.Run(name, func(t *testing.T) {
			inner := newMockFileSystem()
			lm, err := NewPersistentLifecycleManager(inner, "policies.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := lm.AddPolicy(kept); err != nil {
				t.Fatal(err)
			}
			lm.fs = &unreadableAfterRenameFS{renamedErrFS: renamedErrFS{renameErrFS{inner: inner}}, stuck: stuck}
			err = lm.AddPolicy(LifecyclePolicy{ID: "failed", Action: "delete", Retention: time.Second})
			if !errors.Is(err, errFS) || errors.Is(err, errPolicyWriteNotUndone) != stuck || errors.Is(err, errUnreadable) != stuck {
				t.Errorf("AddPolicy = %v, want errFS, and errPolicyWriteNotUndone: %v", err, stuck)
			}
			if stuck {
				return
			}
			lm.fs = inner
			if got, err := lm.GetPolicies(); err != nil || !slices.Equal(got, []LifecyclePolicy{kept}) {
				t.Errorf("policies = %+v, %v; want %+v", got, err, kept)
			}
		})
	}
}
