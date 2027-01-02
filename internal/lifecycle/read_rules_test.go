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

// lockedStore tells the revisions of its policies. Its GetPolicies gives other
// policies than the revisions, as that of a wrapper can.
type lockedStore struct {
	common.Storage
	held  []Held
	err   error
	gives []common.LifecyclePolicy
	// refuses is the error of GetPolicies.
	refuses error
	// kept, when not nil, is the lock GetPolicies waits for.
	kept chan struct{}
	asks atomic.Int32
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[common.LifecyclePolicy] {
		if store, ok := v.(*lockedStore); ok {
			return store
		}
		return nil
	})
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		if store, ok := v.(*cloudStore); ok {
			return func() ([]common.LifecyclePolicy, []string, error) {
				return store.inForce, store.providerOnly, store.err
			}
		}
		return nil
	})
}

func (s *lockedStore) Held(ctx context.Context) ([]Held, error) {
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	return s.held, s.err
}

func (s *lockedStore) WhileHeld(context.Context, []Held, func([]Held)) (bool, error) {
	return false, errors.New("not called for a read")
}

func (s *lockedStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	s.asks.Add(1)
	if s.kept != nil {
		<-s.kept
	}
	return s.gives, s.refuses
}

// deletes returns a policy that deletes after an hour.
func deletes(id string) common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: id, Prefix: id + "/", Retention: time.Hour, Action: "delete"}
}

func ids(policies []common.LifecyclePolicy) []string {
	var ids []string
	for i := range policies {
		ids = append(ids, policies[i].ID)
	}
	return ids
}

// TestReadRulesContext_AsksTheStorage: the policies are those GetPolicies of the
// storage gives, not all it has a revision of, and its error is the answer. An
// error of the revisions is the answer too, and GetPolicies is not called then,
// since its wait for the same lock could have no end.
func TestReadRulesContext_AsksTheStorage(t *testing.T) {
	plain, tagged, hidden := deletes("plain"), deletes("tagged"), deletes("hidden")
	providerrule.Mark(&tagged)
	held := []Held{{Policy: plain, Revision: "1"}, {Policy: tagged, Revision: "2"}, {Policy: hidden, Revision: "3"}}
	unreadable := errors.New("no permission")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx     context.Context
		err     error
		refuses error
		want    error
		asks    int32
	}{
		"read":       {ctx: t.Context(), asks: 1},
		"refused":    {ctx: t.Context(), refuses: unreadable, want: unreadable, asks: 1},
		"ended":      {ctx: ended, want: context.Canceled},
		"unreadable": {ctx: t.Context(), err: unreadable, want: unreadable},
	} {
		t.Run(name, func(t *testing.T) {
			store := &lockedStore{held: held, err: tc.err, gives: []common.LifecyclePolicy{plain, tagged}, refuses: tc.refuses}
			rules, err := ReadRulesContext(tc.ctx, store)
			if !errors.Is(err, tc.want) {
				t.Errorf("ReadRulesContext error = %v, want %v", err, tc.want)
			}
			if asks := store.asks.Load(); asks != tc.asks {
				t.Errorf("GetPolicies was called %d times, want %d", asks, tc.asks)
			}
			if tc.want != nil {
				return
			}
			if got := ids(rules.Policies); !slices.Equal(got, []string{"plain", "tagged"}) || !slices.Equal(rules.ProviderOnly, []string{"tagged"}) {
				t.Errorf("policies %q, provider only %q, want plain and tagged, and tagged", got, rules.ProviderOnly)
			}
		})
	}
}

// TestReadRulesContext_BoundsTheWait: a lock taken after the read of the
// revisions does not keep the pass beyond ctx or policyReadWait.
func TestReadRulesContext_BoundsTheWait(t *testing.T) {
	previous := policyReadWait
	t.Cleanup(func() { policyReadWait = previous })
	for name, tc := range map[string]struct {
		ctx, wait time.Duration
		want      error
	}{
		"end of the context": {ctx: 20 * time.Millisecond, wait: time.Minute, want: context.DeadlineExceeded},
		"end of the wait":    {ctx: time.Minute, wait: 20 * time.Millisecond, want: common.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			policyReadWait = tc.wait
			store := &lockedStore{kept: make(chan struct{})}
			defer close(store.kept)
			ctx, cancel := context.WithTimeout(t.Context(), tc.ctx)
			defer cancel()
			if _, err := ReadRulesContext(ctx, store); !errors.Is(err, tc.want) {
				t.Errorf("ReadRulesContext error = %v, want %v", err, tc.want)
			}
		})
	}
}

// cloudStore has a reader of the provider's rules, and its GetPolicies gives
// other ones, as that of a wrapper that embeds a cloud store can.
type cloudStore struct {
	common.Storage
	inForce      []common.LifecyclePolicy
	providerOnly []string
	err          error
	gives        []common.LifecyclePolicy
	refuses      error
}

func (s *cloudStore) GetPolicies() ([]common.LifecyclePolicy, error) { return s.gives, s.refuses }

// TestReadRulesContext_ReaderNarrows: the reader of a cloud store adds no rule
// to those GetPolicies gives. It takes out a rule that is not in force, and
// names the rules left to the provider, but none that was not given.
func TestReadRulesContext_ReaderNarrows(t *testing.T) {
	plain, tagged, hidden, hiddenTagged, disabled := deletes("plain"), deletes("tagged"), deletes("hidden"), deletes("hidden tagged"), deletes("disabled")
	providerrule.Mark(&tagged)
	providerrule.Mark(&hiddenTagged)
	refused, unread := errors.New("no permission"), errors.New("no answer")
	for name, tc := range map[string]struct{ refuses, err, want error }{
		"read":    {},
		"refused": {refuses: refused, want: refused},
		"unread":  {err: unread, want: unread},
	} {
		t.Run(name, func(t *testing.T) {
			rules, err := ReadRulesContext(t.Context(), &cloudStore{
				inForce:      []common.LifecyclePolicy{plain, tagged, hidden, hiddenTagged},
				providerOnly: []string{"tagged", "hidden tagged", "no policy"},
				err:          tc.err,
				gives:        []common.LifecyclePolicy{plain, tagged, disabled},
				refuses:      tc.refuses,
			})
			if !errors.Is(err, tc.want) {
				t.Errorf("ReadRulesContext error = %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				return
			}
			if got, want := ids(rules.Policies), []string{"plain", "tagged"}; !slices.Equal(got, want) {
				t.Errorf("policies %q, want %q", got, want)
			}
			if want := []string{"tagged", "no policy"}; !slices.Equal(rules.ProviderOnly, want) {
				t.Errorf("provider only %q, want %q", rules.ProviderOnly, want)
			}
		})
	}
}

// TestReadRulesContext_LeavesChangedRules: a rule whose prefix, action or
// retention changed under the same ID between the two reads is not given, in
// neither form, and a rule that stayed the same is.
func TestReadRulesContext_LeavesChangedRules(t *testing.T) {
	for name, change := range map[string]func(*common.LifecyclePolicy){
		"prefix":    func(p *common.LifecyclePolicy) { p.Prefix = "other/" },
		"action":    func(p *common.LifecyclePolicy) { p.Action = "archive" },
		"retention": func(p *common.LifecyclePolicy) { p.Retention = 2 * time.Hour },
	} {
		t.Run(name, func(t *testing.T) {
			changed := deletes("changed")
			change(&changed)
			rules, err := ReadRulesContext(t.Context(), &cloudStore{
				gives:   []common.LifecyclePolicy{deletes("changed"), deletes("same")},
				inForce: []common.LifecyclePolicy{changed, deletes("same")},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := ids(rules.Policies), []string{"same"}; !slices.Equal(got, want) {
				t.Errorf("policies %q, want %q", got, want)
			}
			if len(rules.ProviderOnly) != 0 {
				t.Errorf("provider only %q, want none", rules.ProviderOnly)
			}
		})
	}
}
