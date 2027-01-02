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

package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// applyPolicies runs the local pass with policies that state their rules in
// full.
func (ctx *CommandContext) applyPolicies(policies []common.LifecyclePolicy) error {
	return ctx.applyLocalPolicies(lifecycle.Rules{Policies: policies})
}

// ruleStore is a pagedStore that keeps its policies, as the local backend does.
type ruleStore struct {
	*pagedStore
	policies []common.LifecyclePolicy
}

func (s *ruleStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	return slices.Clone(s.policies), nil
}

func (s *ruleStore) CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error) {
	return common.CurrentPolicy(s, policy)
}

// newRuleStore returns a ruleStore with keys that holds one policy, which
// deletes what is under "a/" after an hour.
func newRuleStore(t *testing.T, keys ...string) *ruleStore {
	t.Helper()
	return &ruleStore{
		pagedStore: newPagedStore(t, keys...),
		policies:   []common.LifecyclePolicy{deletePolicy("expire", "a/")},
	}
}

func (s *ruleStore) command() *CommandContext {
	return &CommandContext{Storage: s, Config: &Config{Backend: BackendLocal}}
}

// TestApplyPoliciesCommand_OneCutoff: an object whose retention ends while the
// pass lists stays, as in the servers' pass: every age is judged against the
// time the pass began.
func TestApplyPoliciesCommand_OneCutoff(t *testing.T) {
	store := newRuleStore(t, "a/due", "a/later")
	store.metadata["a/later"].LastModified = time.Now().Add(-time.Hour + 2*time.Second)
	store.listed = func(int, *common.ListResult) error {
		time.Sleep(2100 * time.Millisecond)
		return nil
	}
	if err := store.command().ApplyPoliciesCommand(); err != nil {
		t.Fatal(err)
	}
	if got, want := store.keys(), []string{"a/later"}; !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
}

// TestApplyPoliciesCommand_ChangedPolicyEnds: a policy that is changed while
// the pass runs acts no more, as in the servers' pass. The pass does not take
// up the new rule, also when it would delete the same objects.
func TestApplyPoliciesCommand_ChangedPolicyEnds(t *testing.T) {
	store := newRuleStore(t, "a/1", "a/2")
	store.listed = func(int, *common.ListResult) error {
		store.policies[0].Retention = 2 * time.Hour
		return nil
	}
	if err := store.command().ApplyPoliciesCommand(); err != nil {
		t.Fatal(err)
	}
	if got, want := store.keys(), []string{"a/1", "a/2"}; !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
}

// providerRuleStore is a store whose provider holds every rule in a form no
// policy states, as an S3 bucket with noncurrent-version expirations only.
type providerRuleStore struct{ *pagedStore }

func init() {
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		if _, ok := v.(providerRuleStore); !ok {
			return nil
		}
		return func() ([]common.LifecyclePolicy, []string, error) { return nil, []string{"old-versions"}, nil }
	})
}

// TestApplyPoliciesCommand_ProviderOnlyRules: a store whose rules all belong to
// the provider is not one without rules. The command fails and names them.
func TestApplyPoliciesCommand_ProviderOnlyRules(t *testing.T) {
	for backend, want := range map[string]error{
		"s3":         ErrPolicyManagedByProvider,
		BackendLocal: common.ErrNotSupported,
	} {
		store := newPagedStore(t, "a/1")
		cmd := &CommandContext{Storage: providerRuleStore{store}, Config: &Config{Backend: backend}}
		err := cmd.ApplyPoliciesCommand()
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "old-versions") {
			t.Errorf("%s: error = %v, want %v naming the rule", backend, err, want)
		}
		if got := store.keys(); !slices.Equal(got, []string{"a/1"}) {
			t.Errorf("%s: objects left: %q, want a/1", backend, got)
		}
	}
}
