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

package local

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestKeyLocks_CancelledWaitKeepsNobodyOut: a writer that waits to be alone
// goes before those that come after it, and when its context ends they go on.
func TestKeyLocks_CancelledWaitKeepsNobodyOut(t *testing.T) {
	var k keyLocks
	unlock := k.lock("a")
	ctx, cancel := context.WithCancel(t.Context())
	alone := make(chan error, 1)
	go func() {
		_, err := k.lockCtx(ctx, sharpKey)
		alone <- err
	}()
	for waiting := false; !waiting; time.Sleep(time.Millisecond) {
		k.gate.mu.Lock()
		waiting = k.gate.empty != nil
		k.gate.mu.Unlock()
	}
	later := make(chan func(), 1)
	go func() { later <- k.lock("b") }()
	select {
	case <-later:
		t.Fatal("a later writer went before the one that waits to be alone")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	if err := <-alone; !errors.Is(err, context.Canceled) {
		t.Fatalf("lockCtx = %v, want Canceled", err)
	}
	(<-later)()
	unlock()
	k.lock(sharpKey)()
	if n := len(k.locks); n != 0 {
		t.Errorf("%d lock entries left after every writer let go, want 0", n)
	}
}
