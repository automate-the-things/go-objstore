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

//go:build gcpstorage

package gcs

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"cloud.google.com/go/storage"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/lifecycletest"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestGCS_AddPolicy_KeepsProviderOnlyRule: a listed rule that a policy does
// not state in full is neither replaced nor doubled when a client sends the
// policy back, also not after the client changed the prefix.
func TestGCS_AddPolicy_KeepsProviderOnlyRule(t *testing.T) {
	cond := storage.LifecycleCondition{AgeInDays: 30, MatchesPrefix: []string{"logs/"}}
	live := cond
	live.Liveness = storage.Archived
	remove := storage.LifecycleAction{Type: storage.DeleteAction}
	move := func(class string) storage.LifecycleAction {
		return storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: class}
	}
	tests := []struct {
		name         string
		rule         storage.LifecycleRule
		providerOnly bool
	}{
		{"delete", storage.LifecycleRule{Action: remove, Condition: cond}, false},
		{"archive", storage.LifecycleRule{Action: move("ARCHIVE"), Condition: cond}, false},
		{"nearline", storage.LifecycleRule{Action: move("NEARLINE"), Condition: cond}, true},
		{"coldline", storage.LifecycleRule{Action: move("COLDLINE"), Condition: cond}, true},
		{"old versions only", storage.LifecycleRule{Action: remove, Condition: live}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := &storage.BucketAttrs{Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{tt.rule}}}
			store := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: attrs}}}
			before := asJSON(t, attrs.Lifecycle.Rules)
			policies, providerOnly, err := store.lifecycleRules()
			if err != nil {
				t.Fatal(err)
			}
			if len(policies) != 1 || slices.Contains(providerOnly, "rule-0") != tt.providerOnly {
				t.Fatalf("policies = %+v, provider only %q, want one policy, provider only: %v", policies, providerOnly, tt.providerOnly)
			}
			err = store.AddPolicy(policies[0])
			if !tt.providerOnly {
				if err != nil {
					t.Fatalf("AddPolicy error = %v, want the rule replaced", err)
				}
				if n := len(attrs.Lifecycle.Rules); n != 1 {
					t.Errorf("%d rules after the replacement, want 1", n)
				}
				return
			}
			if !errors.Is(err, common.ErrProviderOnlyPolicy) {
				t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
			}
			moved, renamed := policies[0], policies[0]
			moved.Prefix, renamed.ID = "", "mine"
			for _, p := range []common.LifecyclePolicy{moved, renamed} {
				if err := store.AddPolicy(p); !errors.Is(err, common.ErrProviderOnlyPolicy) {
					t.Errorf("AddPolicy(%+v) error = %v, want ErrProviderOnlyPolicy", p, err)
				}
			}
			if after := asJSON(t, attrs.Lifecycle.Rules); after != before {
				t.Errorf("rules = %s, want them unchanged: %s", after, before)
			}
		})
	}
}

// TestGCS_RemovePolicy_KeepsRuleWithSameCondition: removing an added policy
// leaves the provider's own rule for the same prefix and age as it was.
func TestGCS_RemovePolicy_KeepsRuleWithSameCondition(t *testing.T) {
	attrs := &storage.BucketAttrs{Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{{
		Action:    storage.LifecycleAction{Type: storage.AbortIncompleteMPUAction},
		Condition: storage.LifecycleCondition{AgeInDays: 7, MatchesPrefix: []string{"logs/"}},
	}}}}
	store := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: attrs}}}
	before := asJSON(t, attrs.Lifecycle.Rules)
	err := store.AddPolicy(common.LifecyclePolicy{ID: "mine", Prefix: "logs/", Retention: 7 * 24 * time.Hour, Action: "delete"})
	if err != nil {
		t.Fatal(err)
	}
	policies, err := store.GetPolicies()
	if err != nil || len(policies) != 1 {
		t.Fatalf("GetPolicies = %+v, %v, want the added policy", policies, err)
	}
	if err := store.RemovePolicy(policies[0].ID); err != nil {
		t.Fatal(err)
	}
	if after := asJSON(t, attrs.Lifecycle.Rules); after != before {
		t.Errorf("rules = %s, want the provider rule alone: %s", after, before)
	}
}

// TestGCS_LifecycleRules_NamesUnlistedRules: a rule that no policy can stand
// for is named as one only GCS can apply.
func TestGCS_LifecycleRules_NamesUnlistedRules(t *testing.T) {
	attrs := &storage.BucketAttrs{Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{
		{Action: storage.LifecycleAction{Type: storage.DeleteAction}, Condition: storage.LifecycleCondition{AgeInDays: 30, MatchesPrefix: []string{"logs/"}}},
		{Action: storage.LifecycleAction{Type: storage.AbortIncompleteMPUAction}, Condition: storage.LifecycleCondition{AgeInDays: 7}},
	}}}
	store := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: attrs}}}
	policies, providerOnly, err := store.lifecycleRules()
	if want := []string{"rule-1"}; err != nil || len(policies) != 1 || !slices.Equal(providerOnly, want) {
		t.Errorf("lifecycleRules = %+v, %q, %v, want one policy and %q", policies, providerOnly, err, want)
	}
}

// TestGCS_PassLeavesProviderRule: a pass does not apply a rule for old versions
// to the live objects, also not through a type that embeds or hides the store.
func TestGCS_PassLeavesProviderRule(t *testing.T) {
	remove := storage.LifecycleAction{Type: storage.DeleteAction}
	store := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: &storage.BucketAttrs{
		Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{
			{Action: remove, Condition: storage.LifecycleCondition{AgeInDays: 30, Liveness: storage.Archived}},
			{Action: remove, Condition: storage.LifecycleCondition{AgeInDays: 30, MatchesPrefix: []string{"logs/"}}},
		}},
	}}}}
	lifecycletest.LeavesProviderRule(t, "rule-0", map[string]common.Storage{
		"store": store, "embedded": struct{ *GCS }{store},
	})
}

// TestGCS_AddPolicy_RefusesIDOfUnlistedRule: the ID of a rule whose action no
// policy can name is refused, and a policy with another ID is still added
// beside that rule.
func TestGCS_AddPolicy_RefusesIDOfUnlistedRule(t *testing.T) {
	attrs := &storage.BucketAttrs{Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{
		{Action: storage.LifecycleAction{Type: storage.AbortIncompleteMPUAction}, Condition: storage.LifecycleCondition{AgeInDays: 7}},
	}}}
	store := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: attrs}}}
	before := asJSON(t, attrs.Lifecycle.Rules)
	policy := common.LifecyclePolicy{ID: "rule-0", Prefix: "logs/", Retention: 30 * 24 * time.Hour, Action: "delete"}
	if err := store.AddPolicy(policy); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
	}
	if after := asJSON(t, attrs.Lifecycle.Rules); after != before {
		t.Errorf("rules = %s, want them unchanged: %s", after, before)
	}
	policy.ID, policy.Prefix, policy.Retention = "mine", "", 7*24*time.Hour
	if err := store.AddPolicy(policy); err != nil || len(attrs.Lifecycle.Rules) != 2 {
		t.Errorf("AddPolicy of another ID = %v with %d rules, want it beside the first", err, len(attrs.Lifecycle.Rules))
	}
}

// TestGCS_AddPolicy_RefusesMarkedPolicy: a policy that another store marked as
// not stating its rule in full does not become a rule for the whole prefix.
func TestGCS_AddPolicy_RefusesMarkedPolicy(t *testing.T) {
	attrs := &storage.BucketAttrs{}
	store := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: attrs}}}
	marked := common.LifecyclePolicy{ID: "tagged", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete"}
	providerrule.Mark(&marked)
	if err := store.AddPolicy(marked); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
	}
	if rules := attrs.Lifecycle.Rules; len(rules) != 0 {
		t.Errorf("rules = %s, want none", asJSON(t, rules))
	}
}
