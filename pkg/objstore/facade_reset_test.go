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

package objstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestResetKeepsDetachedFacade checks the state a lookup works on when a Reset
// comes between its read of the facade and its read of the backends.
func TestResetKeepsDetachedFacade(t *testing.T) {
	resetFacade(t)
	if err := Initialize(twoMemoryBackends()); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	f := current()
	Reset()

	f.mu.RLock()
	defer f.mu.RUnlock()
	for _, name := range []string{"a", "b"} {
		if f.backends[name] == nil {
			t.Errorf("backend %q is gone from the facade a lookup holds", name)
		}
	}
	if IsInitialized() {
		t.Error("IsInitialized() = true after Reset()")
	}
}

// TestLookupsDuringReset checks that a lookup of a configured backend beside a
// Reset finds it or reports that the facade is not initialized.
func TestLookupsDuringReset(t *testing.T) {
	resetFacade(t)
	ctx, cancel := context.WithTimeout(t.Context(), concurrentTestTimeout)
	defer cancel()

	const readers, rounds = 4, 500
	stop := make(chan struct{})
	errCh := make(chan error, 2*readers)
	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := Backend("b"); err != nil && !errors.Is(err, ErrNotInitialized) {
					errCh <- fmt.Errorf("Backend: %w", err)
					return
				}
				if _, err := DefaultBackend(); err != nil && !errors.Is(err, ErrNotInitialized) {
					errCh <- fmt.Errorf("DefaultBackend: %w", err)
					return
				}
			}
		})
	}
	for range rounds {
		if err := Initialize(twoMemoryBackends()); err != nil {
			t.Errorf("Initialize: %v", err)
			break
		}
		Reset()
	}
	close(stop)
	waitOrTimeout(ctx, t, &wg)
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

// TestResetDuringInitialize runs a Reset, and then another Initialize, while an
// Initialize is creating its backend.
func TestResetDuringInitialize(t *testing.T) {
	for name, tc := range map[string]struct {
		during func() error
		want   []string
	}{
		"reset": {func() error { Reset(); return nil }, nil},
		"reset and initialize": {func() error {
			Reset()
			return Initialize(&FacadeConfig{Backends: map[string]common.Storage{"newer": memory.New()}})
		}, []string{"newer"}},
	} {
		t.Run(name, func(t *testing.T) {
			resetFacade(t)
			const backendType = "reset-during-initialize"
			factory.RegisterStorage(backendType, func(map[string]string, common.Credentials) (common.Storage, error) {
				return memory.New(), tc.during()
			})
			err := Initialize(&FacadeConfig{BackendConfigs: map[string]BackendConfig{"older": {Type: backendType}}})
			if err != nil {
				t.Fatalf("Initialize: %v", err)
			}
			if got := Backends(); len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
				t.Errorf("Backends() = %v, want %v", got, tc.want)
			}

			// The facade takes a new configuration after the next Reset.
			Reset()
			if err := Initialize(twoMemoryBackends()); err != nil {
				t.Fatalf("Initialize after Reset: %v", err)
			}
			if _, err := Backend("b"); err != nil {
				t.Errorf("Backend(b): %v", err)
			}
		})
	}
}
