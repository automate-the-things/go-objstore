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
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// errLockHeld is the answer of a waitingStore whose reader did not give up.
var errLockHeld = errors.New("the lock stayed held")

// waitingStore tells the revisions of its policies, and the read of them waits
// for a lock that another process holds.
type waitingStore struct {
	common.Storage
	waiting chan struct{}
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[common.LifecyclePolicy] {
		if store, ok := v.(*waitingStore); ok {
			return store
		}
		return nil
	})
}

func (s *waitingStore) Held(ctx context.Context) ([]policyrev.Held[common.LifecyclePolicy], error) {
	close(s.waiting)
	select {
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-time.After(2 * time.Second):
		return nil, errLockHeld
	}
}

func (s *waitingStore) WhileHeld(context.Context, []policyrev.Held[common.LifecyclePolicy], func([]policyrev.Held[common.LifecyclePolicy])) (bool, error) {
	return false, errLockHeld
}

// TestApplyPolicies_ContextEndsPolicyRead: the first read of the policies ends
// with the context of the caller, whether that ended before the read or ends
// while the read waits.
func TestApplyPolicies_ContextEndsPolicyRead(t *testing.T) {
	for name, endsInWait := range map[string]bool{"before the read": false, "in the wait": true} {
		t.Run(name, func(t *testing.T) {
			store := &waitingStore{Storage: memory.New(), waiting: make(chan struct{})}
			Reset()
			t.Cleanup(Reset)
			if err := Initialize(&FacadeConfig{
				Backends:       map[string]common.Storage{"mem": store},
				DefaultBackend: "mem",
			}); err != nil {
				t.Fatalf("Initialize: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if endsInWait {
				go func() {
					<-store.waiting
					cancel()
				}()
			} else {
				cancel()
			}
			result, err := ApplyPolicies(ctx, "", nil)
			if result != nil || !errors.Is(err, context.Canceled) {
				t.Errorf("ApplyPolicies = %+v, %v, want no result and context.Canceled", result, err)
			}
		})
	}
}
