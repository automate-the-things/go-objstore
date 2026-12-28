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

package lifecycle

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// blockedStore answers no call before release is closed.
type blockedStore struct {
	common.Storage
	release chan struct{}
	reader  bool         // the reader blocks, and not GetPolicies
	calls   atomic.Int32 // of the one that blocks
}

func (b *blockedStore) wait() ([]common.LifecyclePolicy, error) {
	b.calls.Add(1)
	<-b.release
	return []common.LifecyclePolicy{deletes("a")}, nil
}

func (b *blockedStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	if b.reader {
		return []common.LifecyclePolicy{deletes("a")}, nil
	}
	return b.wait()
}

// uncomparableStore is a wrapper whose values Go cannot compare.
type uncomparableStore struct {
	*blockedStore
	_ []string
}

func init() {
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		if store, ok := v.(*blockedStore); ok && store.reader {
			return func() ([]common.LifecyclePolicy, []string, error) {
				policies, err := store.wait()
				return policies, nil, err
			}
		}
		return nil
	})
}

// TestReadRulesContext_BlockedStoreHasOneCall: reads of a store that gives no
// answer all end, and leave one call behind and not one each. Another store is
// read meanwhile, and the store itself once it answers again.
func TestReadRulesContext_BlockedStoreHasOneCall(t *testing.T) {
	previous := policyReadWait
	t.Cleanup(func() { policyReadWait = previous })
	for name, tc := range map[string]struct {
		reader bool
		wrap   func(store *blockedStore) common.Storage
	}{
		"policies":       {wrap: func(store *blockedStore) common.Storage { return store }},
		"provider rules": {reader: true, wrap: func(store *blockedStore) common.Storage { return store }},
		"not comparable": {wrap: func(store *blockedStore) common.Storage { return uncomparableStore{blockedStore: store} }},
	} {
		t.Run(name, func(t *testing.T) {
			policyReadWait = 10 * time.Millisecond
			store := &blockedStore{release: make(chan struct{}), reader: tc.reader}
			for i := range 5 {
				if _, err := ReadRulesContext(t.Context(), tc.wrap(store)); !errors.Is(err, common.ErrUnavailable) {
					t.Errorf("read %d: error = %v, want %v", i, err, common.ErrUnavailable)
				}
			}
			if calls := store.calls.Load(); calls != 1 {
				t.Errorf("%d calls are blocked after 5 reads, want 1", calls)
			}

			policyReadWait = time.Minute
			if _, err := ReadRulesContext(t.Context(), &stalledStore{}); err != nil {
				t.Errorf("ReadRulesContext of another store = %v", err)
			}
			close(store.release)
			rules, err := ReadRulesContext(t.Context(), tc.wrap(store))
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(rules.Policies); !slices.Equal(got, []string{"a"}) {
				t.Errorf("policies %q once the store answers, want a", got)
			}
			if calls := store.calls.Load(); calls != 2 {
				t.Errorf("%d calls after the store answers, want a second one", calls)
			}
		})
	}
}
