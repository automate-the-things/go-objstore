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

package grpc

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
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
	server, err := newTestServer(t, store)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := server.GetPolicies(context.Background(), &objstorepb.GetPoliciesRequest{})
	if err != nil || len(listed.Policies) != 2 {
		t.Fatalf("GetPolicies = %v, %v, want two policies", listed, err)
	}
	for _, policy := range listed.Policies {
		tagged := policy.Id == "tagged"
		if policy.ProviderOnly != tagged {
			t.Errorf("%s: provider_only = %v, want %v", policy.Id, policy.ProviderOnly, tagged)
		}
		policy.Id += "-copy"
		_, err := server.AddPolicy(context.Background(), &objstorepb.AddPolicyRequest{Policy: policy})
		if !tagged && err != nil {
			t.Errorf("AddPolicy of %s: %v", policy.Id, err)
		}
		if tagged && (status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), common.ErrProviderOnlyPolicy.Error())) {
			t.Errorf("AddPolicy of %s = %v, want InvalidArgument with ErrProviderOnlyPolicy", policy.Id, err)
		}
	}
	if got, err := store.GetPolicies(); err != nil || len(got) != 3 {
		t.Errorf("policies = %+v, %v, want tagged, plain and plain-copy", got, err)
	}
}
