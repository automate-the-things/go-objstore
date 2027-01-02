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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/policyrev"
)

// slowPolicyAnswer ends a blocked file operation, so that a holder that waits
// for it gets an answer and the test fails without a hang.
const slowPolicyAnswer = 2 * time.Second

// blockedPolicyFS is a file system with a policy lock. While blocked is set, an
// open of the policy file, or of the lock file with lockFile, waits for release.
type blockedPolicyFS struct {
	*mockFileSystem
	lockFile bool
	blocked  atomic.Bool
	release  chan struct{}
	opens    atomic.Int32 // that were blocked
	locked   atomic.Int32 // locks not yet released
}

func (b *blockedPolicyFS) wait() {
	if !b.blocked.Load() {
		return
	}
	b.opens.Add(1)
	select {
	case <-b.release:
	case <-time.After(slowPolicyAnswer):
	}
}

func (b *blockedPolicyFS) OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
	if !b.lockFile {
		b.wait()
	}
	return b.mockFileSystem.OpenFile(name, flag, perm)
}

func (b *blockedPolicyFS) LockPolicyFile(name string) (func(), error) {
	return b.LockPolicyFileContext(context.Background(), name)
}

func (b *blockedPolicyFS) LockPolicyFileContext(context.Context, string) (func(), error) {
	if b.lockFile {
		b.wait()
	}
	b.locked.Add(1)
	return func() { b.locked.Add(-1) }, nil
}

// TestPersistentHolder_BlockedFileEndsAtTheLimit: while an open of the policy
// file or its lock file gives no answer, every attempt ends at the limit without
// a removal. The attempts leave one open behind, and no lock once it returns.
func TestPersistentHolder_BlockedFileEndsAtTheLimit(t *testing.T) {
	for name, lockFile := range map[string]bool{"policy file": false, "lock file": true} {
		t.Run(name, func(t *testing.T) {
			fs := &blockedPolicyFS{mockFileSystem: newMockFileSystem(), lockFile: lockFile, release: make(chan struct{})}
			manager := mustManager(t, fs)
			if err := manager.AddPolicy(LifecyclePolicy{ID: "a", Prefix: "a/", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			holder := policyrev.Of[LifecyclePolicy](manager)
			want, err := holder.Held(t.Context())
			if err != nil || len(want) != 1 {
				t.Fatalf("Held() = %v, %v, want one policy", want, err)
			}

			setPolicyLockWait(t, 20*time.Millisecond)
			fs.blocked.Store(true)
			var removed atomic.Int32
			for i := range 3 {
				if _, err := holder.Held(t.Context()); !errors.Is(err, ErrUnavailable) {
					t.Errorf("attempt %d: Held() = %v, want ErrUnavailable", i, err)
				}
				held, err := holder.WhileHeld(t.Context(), want, func([]policyrev.Held[LifecyclePolicy]) { removed.Add(1) })
				if held || !errors.Is(err, ErrUnavailable) {
					t.Errorf("attempt %d: WhileHeld() = %t, %v, want ErrUnavailable", i, held, err)
				}
			}
			if opens := fs.opens.Load(); opens != 1 {
				t.Errorf("%d opens are blocked after 6 attempts, want 1", opens)
			}

			fs.blocked.Store(false)
			close(fs.release)
			policyLockWait = time.Minute
			held, err := holder.WhileHeld(t.Context(), want, func([]policyrev.Held[LifecyclePolicy]) {
				removed.Add(1)
				if locks := fs.locked.Load(); locks != 1 {
					t.Errorf("%d locks are held during the removal, want 1", locks)
				}
			})
			if err != nil || !held {
				t.Errorf("WhileHeld() = %t, %v once the file answers, want true", held, err)
			}
			if got := removed.Load(); got != 1 {
				t.Errorf("%d removals, want only the one after the file answers", got)
			}
			if locks := fs.locked.Load(); locks != 0 {
				t.Errorf("%d locks are left, want none", locks)
			}
		})
	}
}

// TestPersistentHolder_LateReadAuthorizesNothing: a read that gives its answer
// after the end of the context is no answer.
func TestPersistentHolder_LateReadAuthorizesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	fs := &cancelingPolicyFS{mockFileSystem: newMockFileSystem(), cancel: func() {}}
	manager := mustManager(t, fs)
	fs.cancel = cancel
	held, err := policyrev.Of[LifecyclePolicy](manager).WhileHeld(ctx, nil, func([]policyrev.Held[LifecyclePolicy]) {
		t.Error("the removal ran after the end of the context")
	})
	if held || !errors.Is(err, context.Canceled) {
		t.Errorf("WhileHeld() = %t, %v, want %v", held, err, context.Canceled)
	}
}

// cancelingPolicyFS ends the context of its caller during an open.
type cancelingPolicyFS struct {
	*mockFileSystem
	cancel func()
}

func (c *cancelingPolicyFS) OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
	c.cancel()
	return c.mockFileSystem.OpenFile(name, flag, perm)
}

// panickingPolicyFS panics in an open once armed.
type panickingPolicyFS struct {
	*mockFileSystem
	armed bool
}

func (p *panickingPolicyFS) OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
	if p.armed {
		panic("no answer")
	}
	return p.mockFileSystem.OpenFile(name, flag, perm)
}

// TestPersistentHolder_PanicReachesTheCaller: a server recovers a panic of its
// request, which it could not do in another goroutine.
func TestPersistentHolder_PanicReachesTheCaller(t *testing.T) {
	fs := &panickingPolicyFS{mockFileSystem: newMockFileSystem()}
	holder := policyrev.Of[LifecyclePolicy](mustManager(t, fs))
	fs.armed = true
	defer func() {
		if got := recover(); got != "no answer" {
			t.Errorf("recovered %v, want the panic of the file system", got)
		}
	}()
	_, err := holder.Held(t.Context())
	t.Errorf("Held() = %v, want a panic", err)
}
