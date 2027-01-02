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
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// slowAnswer is how long a stalled call takes, so that a reader that waits for
// it gets an answer and the test fails without a hang.
const slowAnswer = 2 * time.Second

// stalledStore can answer slowly in each step of a read.
type stalledStore struct {
	common.Storage
	revisions, policies, reader bool
	calls                       atomic.Int32
}

func stall(ctx context.Context, slow bool) error {
	if !slow {
		return nil
	}
	select {
	case <-ctx.Done():
		return errors.New("the store words it in its own way")
	case <-time.After(slowAnswer):
		return nil
	}
}

func (s *stalledStore) Held(ctx context.Context) ([]Held, error) { return nil, stall(ctx, s.revisions) }

func (s *stalledStore) WhileHeld(context.Context, []Held, func([]Held)) (bool, error) {
	return false, errors.New("not called for a read")
}

func (s *stalledStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	s.calls.Add(1)
	return nil, stall(context.Background(), s.policies)
}

// sourcedStore is a cloud store that reads its rules with a context.
type sourcedStore struct {
	common.Storage
	slow  bool
	calls atomic.Int32 // of GetPolicies
	reads atomic.Int32 // with a context
}

func (s *sourcedStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	s.calls.Add(1)
	return []common.LifecyclePolicy{deletes("a"), deletes("b")}, nil
}

func (s *sourcedStore) testSource() *providerrule.Source[common.LifecyclePolicy] {
	return &providerrule.Source[common.LifecyclePolicy]{
		Store: s,
		Read: func(ctx context.Context) ([]common.LifecyclePolicy, []string, error) {
			s.reads.Add(1)
			err := stall(ctx, s.slow)
			return []common.LifecyclePolicy{deletes("a"), deletes("b")}, []string{"b"}, err
		},
	}
}

// narrowedStore embeds a cloud store and hides one of its rules.
type narrowedStore struct {
	*sourcedStore
	refuses error
}

func (s narrowedStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{deletes("a")}, s.refuses
}

// panickingStore has a GetPolicies that panics.
type panickingStore struct{ common.Storage }

func (panickingStore) GetPolicies() ([]common.LifecyclePolicy, error) { panic("no answer") }

func init() {
	policyrev.Register(func(v any) policyrev.Holder[common.LifecyclePolicy] {
		if store, ok := v.(*stalledStore); ok && store.revisions {
			return store
		}
		return nil
	})
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		if store, ok := v.(*stalledStore); ok && store.reader {
			return func() ([]common.LifecyclePolicy, []string, error) {
				return nil, nil, stall(context.Background(), true)
			}
		}
		return nil
	})
	providerrule.RegisterSource(func(v any) *providerrule.Source[common.LifecyclePolicy] {
		if source, ok := v.(interface {
			testSource() *providerrule.Source[common.LifecyclePolicy]
		}); ok {
			return source.testSource()
		}
		return nil
	})
}

// TestReadRulesContext_OneDeadline: whichever step of the read gets no answer,
// the caller gets one at the end of its context and after policyReadWait.
func TestReadRulesContext_OneDeadline(t *testing.T) {
	previous := policyReadWait
	t.Cleanup(func() { policyReadWait = previous })
	stores := map[string]func() common.Storage{
		"revisions":       func() common.Storage { return &stalledStore{revisions: true} },
		"policies":        func() common.Storage { return &stalledStore{policies: true} },
		"provider rules":  func() common.Storage { return &stalledStore{reader: true} },
		"source":          func() common.Storage { return &sourcedStore{slow: true} },
		"embedded source": func() common.Storage { return narrowedStore{sourcedStore: &sourcedStore{slow: true}} },
	}
	for end, tc := range map[string]struct {
		ctx, wait time.Duration
		want      error
	}{
		"end of the context": {ctx: 20 * time.Millisecond, wait: time.Minute, want: context.DeadlineExceeded},
		"end of the wait":    {ctx: time.Minute, wait: 20 * time.Millisecond, want: common.ErrUnavailable},
	} {
		for name, store := range stores {
			t.Run(name+", "+end, func(t *testing.T) {
				policyReadWait = tc.wait
				ctx, cancel := context.WithTimeout(t.Context(), tc.ctx)
				defer cancel()
				if _, err := ReadRulesContext(ctx, store()); !errors.Is(err, tc.want) {
					t.Errorf("ReadRulesContext error = %v, want %v", err, tc.want)
				}
			})
		}
	}
}

// TestReadRulesContext_EndedContextMakesNoCall: a store without a context in its
// calls is not asked for a caller that is gone.
func TestReadRulesContext_EndedContextMakesNoCall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	store := &stalledStore{}
	if _, err := ReadRulesContext(ctx, store); !errors.Is(err, context.Canceled) {
		t.Errorf("ReadRulesContext error = %v, want %v", err, context.Canceled)
	}
	if calls := store.calls.Load(); calls != 0 {
		t.Errorf("GetPolicies was called %d times, want none", calls)
	}
}

// TestReadRulesContext_Source: a cloud store is read once, with the context. A
// type that embeds it is heard first, so the rule it hides stays hidden and its
// refusal is the answer.
func TestReadRulesContext_Source(t *testing.T) {
	store := &sourcedStore{}
	rules, err := ReadRulesContext(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(rules.Policies); !slices.Equal(got, []string{"a", "b"}) || !slices.Equal(rules.ProviderOnly, []string{"b"}) {
		t.Errorf("policies %q, provider only %q, want a and b, and b", got, rules.ProviderOnly)
	}
	if calls, reads := store.calls.Load(), store.reads.Load(); calls != 0 || reads != 1 {
		t.Errorf("%d calls of GetPolicies and %d reads with a context, want 0 and 1", calls, reads)
	}

	rules, err = ReadRulesContext(t.Context(), narrowedStore{sourcedStore: store})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(rules.Policies); !slices.Equal(got, []string{"a"}) || len(rules.ProviderOnly) != 0 {
		t.Errorf("policies %q, provider only %q, want a and none", got, rules.ProviderOnly)
	}
	refused := errors.New("no permission")
	if _, err := ReadRulesContext(t.Context(), narrowedStore{sourcedStore: store, refuses: refused}); !errors.Is(err, refused) {
		t.Errorf("ReadRulesContext error = %v, want %v", err, refused)
	}
}

// TestReadRulesContext_PanicReachesTheCaller: a server recovers a panic of its
// request, which it could not do in another goroutine.
func TestReadRulesContext_PanicReachesTheCaller(t *testing.T) {
	defer func() {
		if got := recover(); got != "no answer" {
			t.Errorf("recovered %v, want the panic of GetPolicies", got)
		}
	}()
	_, err := ReadRulesContext(t.Context(), panickingStore{})
	t.Errorf("ReadRulesContext error = %v, want a panic", err)
}
