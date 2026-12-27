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
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// lockedStore tells the revisions of its policies, and its GetPolicies would
// wait for a lock that another process holds.
type lockedStore struct {
	common.Storage
	held []Held
	err  error
	asks int
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[common.LifecyclePolicy] {
		if store, ok := v.(*lockedStore); ok {
			return store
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

func (s *lockedStore) WhileHeld(context.Context, []Held, func()) (bool, error) {
	return false, errors.New("not called for a read")
}

func (s *lockedStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	s.asks++
	return nil, errors.New("this wait has no end")
}

// TestReadRulesContext_ReadsTheRevisionsOnly: the policies come from the read
// of the revisions, whose wait ends with the context. An error of that read is
// the answer, and no second read follows.
func TestReadRulesContext_ReadsTheRevisionsOnly(t *testing.T) {
	policies := []common.LifecyclePolicy{
		{ID: "plain", Prefix: "a/", Retention: time.Hour, Action: "delete"},
		{ID: "tagged", Retention: time.Hour, Action: "delete"},
	}
	providerrule.Mark(&policies[1])
	held := []Held{{Policy: policies[0], Revision: "1"}, {Policy: policies[1], Revision: "2"}}
	unreadable := errors.New("no permission")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want error
	}{
		"read":       {ctx: t.Context()},
		"ended":      {ctx: ended, want: context.Canceled},
		"unreadable": {ctx: t.Context(), err: unreadable, want: unreadable},
	} {
		t.Run(name, func(t *testing.T) {
			store := &lockedStore{held: held, err: tc.err}
			rules, err := ReadRulesContext(tc.ctx, store)
			if !errors.Is(err, tc.want) {
				t.Errorf("ReadRulesContext error = %v, want %v", err, tc.want)
			}
			if store.asks != 0 {
				t.Errorf("GetPolicies was called %d times, want none", store.asks)
			}
			if tc.want != nil {
				return
			}
			if len(rules.Policies) != 2 || rules.Policies[0].ID != "plain" || !slices.Equal(rules.ProviderOnly, []string{"tagged"}) {
				t.Errorf("rules = %+v, want both policies and tagged as provider only", rules)
			}
		})
	}
}
