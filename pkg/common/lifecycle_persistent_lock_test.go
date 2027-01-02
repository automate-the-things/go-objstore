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
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/policyrev"
)

// countingLockFS is a file system whose only policy lock has a wait without an
// end. It counts the calls that are under way and the locks not yet released.
type countingLockFS struct {
	*mockFileSystem
	lock chan struct{} // holds one value while the lock is taken

	mutex       sync.Mutex
	outstanding int
	most        int // of outstanding at one time
	taken       int
	released    int
}

func newCountingLockFS() *countingLockFS {
	return &countingLockFS{mockFileSystem: newMockFileSystem(), lock: make(chan struct{}, 1)}
}

func (c *countingLockFS) LockPolicyFile(string) (func(), error) {
	c.mutex.Lock()
	c.outstanding++
	c.most = max(c.most, c.outstanding)
	c.mutex.Unlock()
	c.lock <- struct{}{}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.outstanding--
	c.taken++
	return func() {
		c.mutex.Lock()
		c.released++
		c.mutex.Unlock()
		<-c.lock
	}, nil
}

// wantReleased waits until no call is under way, and checks that no two calls
// ever were and that each lock was released once.
func (c *countingLockFS) wantReleased(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mutex.Lock()
		outstanding, most, taken, released := c.outstanding, c.most, c.taken, c.released
		c.mutex.Unlock()
		if outstanding == 0 && taken == released {
			if most != 1 {
				t.Errorf("%d calls of LockPolicyFile were under way at one time, want 1", most)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d calls under way, %d locks taken and %d released", outstanding, taken, released)
		}
		time.Sleep(time.Millisecond)
	}
}

// setPolicyLockWait changes the limit for one test.
func setPolicyLockWait(t *testing.T, wait time.Duration) {
	t.Helper()
	old := policyLockWait
	policyLockWait = wait
	t.Cleanup(func() { policyLockWait = old })
}

// TestPersistentHolder_KeptLockCostsOneCall: attempts on a lock that stays held
// all end with the timeout error and share one call of LockPolicyFile. The lock
// that call gets too late is released once, and the next attempt gets it.
func TestPersistentHolder_KeptLockCostsOneCall(t *testing.T) {
	setPolicyLockWait(t, 5*time.Millisecond)
	fs := newCountingLockFS()
	holder := policyrev.Of[LifecyclePolicy](mustManager(t, fs))
	fs.lock <- struct{}{} // another process has the lock
	for i := range 20 {
		if _, err := holder.Held(t.Context()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("attempt %d: Held() = %v, want ErrUnavailable", i, err)
		}
	}
	fs.mutex.Lock()
	outstanding := fs.outstanding
	fs.mutex.Unlock()
	if outstanding != 1 {
		t.Errorf("%d calls of LockPolicyFile are under way after 20 attempts, want 1", outstanding)
	}
	<-fs.lock
	fs.wantReleased(t)

	policyLockWait = 5 * time.Second
	if _, err := holder.Held(t.Context()); err != nil {
		t.Errorf("Held() after the release = %v", err)
	}
	fs.wantReleased(t)
}

// TestPersistentHolder_LaterAttemptGetsTheLock: an attempt that waits when the
// call of an earlier, ended one gets the lock has it.
func TestPersistentHolder_LaterAttemptGetsTheLock(t *testing.T) {
	setPolicyLockWait(t, 5*time.Millisecond)
	fs := newCountingLockFS()
	lm := mustManager(t, fs)
	holder := policyrev.Of[LifecyclePolicy](lm)
	fs.lock <- struct{}{}
	if _, err := holder.Held(t.Context()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Held() = %v, want ErrUnavailable", err)
	}
	policyLockWait = 5 * time.Second
	got := make(chan error, 1)
	go func() {
		_, err := holder.Held(t.Context())
		got <- err
	}()
	for waiting := false; !waiting; time.Sleep(time.Millisecond) {
		lm.acquire.Lock()
		waiting = lm.acquiring != nil && lm.acquiring.waiters == 1
		lm.acquire.Unlock()
	}
	<-fs.lock
	if err := <-got; err != nil {
		t.Errorf("Held() = %v, want the lock", err)
	}
	fs.wantReleased(t)
	if fs.taken != 1 {
		t.Errorf("the lock was taken %d times, want once", fs.taken)
	}
}

// TestPersistentHolder_AttemptsTakeTurns: attempts at the same time each get the
// lock, one after another, with one call of LockPolicyFile under way. Some of
// them give up, and no lock is lost with them.
func TestPersistentHolder_AttemptsTakeTurns(t *testing.T) {
	setPolicyLockWait(t, 10*time.Second)
	fs := newCountingLockFS()
	lm := mustManager(t, fs)
	holder := policyrev.Of[LifecyclePolicy](lm)
	var acting sync.Mutex
	var attempts sync.WaitGroup
	for i := range 40 {
		attempts.Go(func() {
			ctx, cancel := context.WithCancel(t.Context())
			if i%2 == 1 {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), time.Duration(i)*50*time.Microsecond)
			}
			defer cancel()
			held, err := holder.WhileHeld(ctx, nil, func([]policyrev.Held[LifecyclePolicy]) {
				if !acting.TryLock() {
					t.Error("two attempts act at the same time")
					return
				}
				defer acting.Unlock()
				time.Sleep(100 * time.Microsecond)
			})
			if i%2 == 0 && (err != nil || !held) {
				t.Errorf("attempt %d: WhileHeld() = %v, %v, want true", i, held, err)
			}
		})
	}
	attempts.Wait()
	fs.wantReleased(t)
}
