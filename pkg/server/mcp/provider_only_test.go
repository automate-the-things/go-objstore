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

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// taggedRuleStore lists the policy with the ID tagged as that of a provider rule
// with a tag filter, which the policy does not state.
type taggedRuleStore struct{ common.Storage }

func (s taggedRuleStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	policies, err := s.Storage.GetPolicies()
	for i := range policies {
		if policies[i].ID == "tagged" {
			providerrule.Mark(&policies[i])
		}
	}
	return policies, err
}

// newTaggedRuleStore holds the policies tagged and plain.
func newTaggedRuleStore(t *testing.T) common.Storage {
	t.Helper()
	store := taggedRuleStore{memory.New()}
	for _, id := range []string{"tagged", "plain"} {
		if err := store.AddPolicy(common.LifecyclePolicy{ID: id, Prefix: id + "/", Retention: time.Hour, Action: "delete"}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// TestPolicyRoundTrip_ProviderOnly: a listed policy that does not state its rule
// in full is marked, and adding it under another ID is refused. A plain policy
// is not marked and can be added again.
func TestPolicyRoundTrip_ProviderOnly(t *testing.T) {
	store := newTaggedRuleStore(t)
	executor := createTestToolExecutor(t, store)
	raw, err := executor.Execute(context.Background(), "objstore_get_policies", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Policies []map[string]any `json:"policies"`
	}
	if err := json.Unmarshal([]byte(raw), &listed); err != nil || len(listed.Policies) != 2 {
		t.Fatalf("listing = %s, %v, want two policies", raw, err)
	}
	for _, policy := range listed.Policies {
		tagged := policy["id"] == "tagged"
		if mark, marked := policy["provider_only"]; marked != tagged || (tagged && mark != true) {
			t.Errorf("%s: provider_only = %v, want it only on tagged", policy["id"], mark)
		}
		policy["id"] = fmt.Sprint(policy["id"], "-copy")
		_, err := executor.Execute(context.Background(), "objstore_add_policy", policy)
		if !tagged && err != nil {
			t.Errorf("adding %v: %v", policy, err)
		}
		if tagged && !errors.Is(err, common.ErrProviderOnlyPolicy) {
			t.Errorf("adding %v = %v, want ErrProviderOnlyPolicy", policy, err)
		}
	}
	if got, err := store.GetPolicies(); err != nil || len(got) != 3 {
		t.Errorf("policies = %+v, %v, want tagged, plain and plain-copy", got, err)
	}
}

// TestAddPolicy_ProviderOnlyType: a mark that is not a boolean could be one the
// caller meant to set, so it is refused.
func TestAddPolicy_ProviderOnlyType(t *testing.T) {
	store := memory.New()
	_, err := createTestToolExecutor(t, store).Execute(context.Background(), "objstore_add_policy", map[string]any{
		"id": "p", "prefix": "a/", "action": "delete", "retention_seconds": float64(3600), "provider_only": "true",
	})
	if !errors.Is(err, ErrInvalidParameter) {
		t.Errorf("AddPolicy = %v, want ErrInvalidParameter", err)
	}
	if got, err := store.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}
