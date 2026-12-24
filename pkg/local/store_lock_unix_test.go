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
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// openStores returns n stores on one directory. They share no lock inside the
// process, as stores in different processes do not.
func openStores(t *testing.T, dir string, n int) []*Local {
	t.Helper()
	stores := make([]*Local, n)
	for i := range stores {
		l := new(Local)
		if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		stores[i] = l
	}
	return stores
}

// setStoreLockWait shortens the bound on the wait for the store lock.
func setStoreLockWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := storeLockWait
	storeLockWait = d
	t.Cleanup(func() { storeLockWait = old })
}

// mustLockStore takes the store lock through l.
func mustLockStore(t *testing.T, l *Local, exclusive bool) (release func()) {
	t.Helper()
	release, err := l.lockStore(t.Context(), exclusive)
	if err != nil {
		t.Fatalf("lockStore(exclusive=%v) = %v", exclusive, err)
	}
	return release
}

// requireStoreLock makes one attempt to take the store lock through l and
// checks whether it was granted.
func requireStoreLock(t *testing.T, l *Local, exclusive, want bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	if want {
		cancel()
		ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	}
	defer cancel()
	release, err := l.lockStore(ctx, exclusive)
	if err == nil {
		release()
	}
	if granted := err == nil; granted != want {
		t.Errorf("lockStore(exclusive=%v) = %v, want granted=%v", exclusive, err, want)
	}
}

func TestStoreLock_SharedAndExclusive(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]

	// Shared goes with shared, in one store and across two.
	first := mustLockStore(t, a, false)
	second := mustLockStore(t, a, false)
	requireStoreLock(t, b, false, true)
	requireStoreLock(t, b, true, false)

	// Two holders in one store release independently.
	first()
	requireStoreLock(t, b, true, false)
	second()
	requireStoreLock(t, b, true, true)

	// Exclusive keeps out both kinds, in its own store as well.
	exclusive := mustLockStore(t, a, true)
	for _, l := range stores {
		requireStoreLock(t, l, false, false)
		requireStoreLock(t, l, true, false)
	}

	// A waiting call gets the lock once it is released.
	granted := make(chan error, 1)
	go func() {
		release, err := b.lockStore(t.Context(), true)
		if err == nil {
			release()
		}
		granted <- err
	}()
	time.Sleep(20 * time.Millisecond)
	exclusive()
	if err := <-granted; err != nil {
		t.Errorf("lockStore after the release = %v", err)
	}

	// The wait is bounded.
	setStoreLockWait(t, 20*time.Millisecond)
	defer mustLockStore(t, a, false)()
	if _, err := b.lockStore(t.Context(), true); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("lockStore past the wait = %v, want ErrUnavailable", err)
	}
}

func TestStoreLock_NameIsReserved(t *testing.T) {
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	mustLockStore(t, l, true)()
	info, err := os.Stat(filepath.Join(dir, common.StoreLockName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode of the lock file = %v, want 0600", info.Mode().Perm())
	}

	ctx, key := t.Context(), common.StoreLockName
	calls := map[string]func() error{
		"Put":            func() error { return l.Put(key, bytes.NewBufferString("x")) },
		"Get":            func() error { _, err := l.Get(key); return err },
		"Delete":         func() error { return l.Delete(key) },
		"GetMetadata":    func() error { _, err := l.GetMetadata(ctx, key); return err },
		"UpdateMetadata": func() error { return l.UpdateMetadata(ctx, key, &common.Metadata{}) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("%s(%q) = %v, want ErrInvalidArgument", name, key, err)
		}
	}

	requireNoKeys(t, l)
}

// requireNoKeys checks that neither listing shows a key.
func requireNoKeys(t *testing.T, l *Local) {
	t.Helper()
	keys, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Errorf("List() = %v, want nothing", keys)
	}
	page, err := l.ListWithOptions(t.Context(), &common.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 0 {
		t.Errorf("ListWithOptions() shows %d objects, want none", len(page.Objects))
	}
}
