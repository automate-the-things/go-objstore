package objstore

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func initKeyLockFacade(t *testing.T) {
	t.Helper()
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{
		Backends:       map[string]common.Storage{"main": newMockStorage("main"), "other": newMockStorage("other")},
		DefaultBackend: "main",
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
}

// heldLocks returns how many keys somebody holds or waits for.
func heldLocks() int {
	putLocks.mu.Lock()
	defer putLocks.mu.Unlock()
	return len(putLocks.entries)
}

func mustLock(t *testing.T, keyRef string) func() {
	t.Helper()
	unlock, err := LockKey(context.Background(), keyRef)
	if err != nil {
		t.Fatalf("LockKey(%q): %v", keyRef, err)
	}
	return unlock
}

func TestLockKey_SameObjectSharesLock(t *testing.T) {
	initKeyLockFacade(t)
	unlock := mustLock(t, "a/b")
	defer unlock()

	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	for _, ref := range []string{"a/b", "main:a/b", "a//b", "./a/b", "a/./b", "a/b/", "main:A/B"} {
		if _, err := LockKey(short, ref); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("LockKey(%q) while a/b is held = %v, want %v", ref, err, context.DeadlineExceeded)
		}
	}
	for _, ref := range []string{"other:a/b", "a/c", "a"} {
		mustLock(t, ref)()
	}
}

func TestLockKey_WaiterEndsWithContext(t *testing.T) {
	initKeyLockFacade(t)
	unlock := mustLock(t, "k")

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() {
		_, err := LockKey(ctx, "k")
		got <- err
	}()
	// The waiter has a reference on the entry once it waits.
	for waiting := false; !waiting; time.Sleep(time.Millisecond) {
		putLocks.mu.Lock()
		waiting = putLocks.entries["main:k"].refs == 2
		putLocks.mu.Unlock()
	}
	select {
	case err := <-got:
		t.Fatalf("LockKey returned %v while the key was held", err)
	default:
	}
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("LockKey after cancel = %v, want %v", err, context.Canceled)
	}

	// The waiter that left does not disturb the holder or later callers.
	unlock()
	mustLock(t, "k")()
	if n := heldLocks(); n != 0 {
		t.Fatalf("%d locks left, want 0", n)
	}
	if _, err := LockKey(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("LockKey of a free key with an ended context = %v, want %v", err, context.Canceled)
	}
}

func TestLockKey_ExcludesAndLeavesNothingBehind(t *testing.T) {
	initKeyLockFacade(t)
	keys := []string{"x", "main:x", "y", "other:x"}
	counts := make(map[string]*int)
	for _, name := range []string{"main:x", "main:y", "other:x"} {
		counts[name] = new(int)
	}

	const rounds = 200
	var wg sync.WaitGroup
	for i := range rounds {
		ref := keys[i%len(keys)]
		wg.Go(func() {
			unlock, err := LockKey(context.Background(), ref)
			if err != nil {
				t.Errorf("LockKey(%q): %v", ref, err)
				return
			}
			defer unlock()
			name, err := lockName(ref)
			if err != nil {
				t.Errorf("lockName(%q): %v", ref, err)
				return
			}
			*counts[name]++ // the race detector reports a lock that does not exclude
		})
	}
	wg.Wait()

	total := 0
	for _, n := range counts {
		total += *n
	}
	if total != rounds {
		t.Errorf("counted %d, want %d", total, rounds)
	}
	if n := heldLocks(); n != 0 {
		t.Errorf("%d locks left, want 0", n)
	}
}

func TestLockKey_UnlockTwice(t *testing.T) {
	initKeyLockFacade(t)
	first := mustLock(t, "k")
	first()
	second := mustLock(t, "k")
	defer second()
	first() // must not release the second holder's lock

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := LockKey(ctx, "k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LockKey while held = %v, want %v", err, context.DeadlineExceeded)
	}
}

func TestLockKey_RefusedReferences(t *testing.T) {
	initKeyLockFacade(t)
	for _, ref := range []string{"", "../a", "/a", "a\\b", "main:"} {
		if _, err := LockKey(context.Background(), ref); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("LockKey(%q) = %v, want %v", ref, err, common.ErrInvalidArgument)
		}
	}
	if _, err := LockKey(context.Background(), "missing:a"); !errors.Is(err, ErrBackendNotFound) {
		t.Errorf("LockKey on an unknown backend = %v, want %v", err, ErrBackendNotFound)
	}
	Reset()
	if _, err := LockKey(context.Background(), "a"); !errors.Is(err, ErrNotInitialized) {
		t.Errorf("LockKey without a facade = %v, want %v", err, ErrNotInitialized)
	}
	if n := heldLocks(); n != 0 {
		t.Errorf("%d locks left, want 0", n)
	}
}
