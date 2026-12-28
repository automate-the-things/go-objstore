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

package unix

import (
	"context"
	"encoding/json"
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
	handler := createTestHandler(t, store)
	call := func(method string, params any) *Response {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return handler.Handle(context.Background(), &Request{JSONRPC: jsonRPCVersion, Method: method, Params: raw, ID: 1})
	}
	raw, err := json.Marshal(call(MethodGetPolicies, map[string]any{}).Result)
	if err != nil {
		t.Fatal(err)
	}
	var listed []map[string]any
	if err := json.Unmarshal(raw, &listed); err != nil || len(listed) != 2 {
		t.Fatalf("listing = %s, %v, want two policies", raw, err)
	}
	for _, policy := range listed {
		tagged := policy["id"] == "tagged"
		if mark, marked := policy["provider_only"]; marked != tagged || (tagged && mark != true) {
			t.Errorf("%s: provider_only = %v, want it only on tagged", policy["id"], mark)
		}
		policy["id"] = fmt.Sprint(policy["id"], "-copy")
		resp := call(MethodAddPolicy, policy)
		if !tagged && resp.Error != nil {
			t.Errorf("adding %v: %+v", policy, resp.Error)
		}
		if tagged && (resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams || resp.Error.Message != common.ErrProviderOnlyPolicy.Error()) {
			t.Errorf("adding %v: error = %+v, want invalid params with ErrProviderOnlyPolicy", policy, resp.Error)
		}
	}
	if got, err := store.GetPolicies(); err != nil || len(got) != 3 {
		t.Errorf("policies = %+v, %v, want tagged, plain and plain-copy", got, err)
	}
}
