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

//go:build azureblob

package azure

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/lifecycletest"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestAzure_AddPolicy_KeepsProviderOnlyRule: a listed rule that a policy does
// not state in full, with all its actions, stays as it is when a client sends
// the policy back.
func TestAzure_AddPolicy_KeepsProviderOnlyRule(t *testing.T) {
	after := func(d float32) *armstorage.DateAfterModification {
		return &armstorage.DateAfterModification{DaysAfterModificationGreaterThan: &d}
	}
	created := func(d float32) *armstorage.DateAfterCreation {
		return &armstorage.DateAfterCreation{DaysAfterCreationGreaterThan: &d}
	}
	remove := &armstorage.ManagementPolicyBaseBlob{Delete: after(365)}
	tests := []struct {
		name         string
		actions      armstorage.ManagementPolicyAction
		providerOnly bool
	}{
		{"delete", armstorage.ManagementPolicyAction{BaseBlob: remove}, false},
		{"archive", armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{TierToArchive: after(30)}}, false},
		{"one and a half days", armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{Delete: after(1.5)}}, false},
		{"one day and a third", armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{TierToArchive: after(4. / 3)}}, false},
		{"delete after half a day", armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{Delete: after(0.5)}}, true},
		{"archive just before one day", armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{TierToArchive: after(0.999)}}, true},
		{"archive then delete", armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{TierToArchive: after(30), Delete: after(365)}}, true},
		{"cool then archive", armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{TierToCool: after(7), TierToArchive: after(30)}}, true},
		{"snapshots", armstorage.ManagementPolicyAction{BaseBlob: remove,
			Snapshot: &armstorage.ManagementPolicySnapShot{Delete: created(7)}}, true},
		{"versions", armstorage.ManagementPolicyAction{BaseBlob: remove,
			Version: &armstorage.ManagementPolicyVersion{Delete: created(7)}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, block, prefix := "r", "blockBlob", "box/logs/"
			client := &mockManagementPoliciesClient{policy: &armstorage.ManagementPolicy{
				Properties: &armstorage.ManagementPolicyProperties{Policy: &armstorage.ManagementPolicySchema{
					Rules: []*armstorage.ManagementPolicyRule{{
						Name: &name,
						Definition: &armstorage.ManagementPolicyDefinition{
							Filters: &armstorage.ManagementPolicyFilter{BlobTypes: []*string{&block}, PrefixMatch: []*string{&prefix}},
							Actions: &tt.actions,
						},
					}},
				}},
			}}
			store := &Azure{containerName: "box", mgmtClient: client}
			before := asJSON(t, client.policy.Properties.Policy.Rules)
			policies, providerOnly, err := store.lifecycleRules()
			if err != nil {
				t.Fatal(err)
			}
			if len(policies) != 1 || slices.Contains(providerOnly, "r") != tt.providerOnly {
				t.Fatalf("policies = %+v, provider only %q, want one policy, provider only: %v", policies, providerOnly, tt.providerOnly)
			}
			err = store.AddPolicy(policies[0])
			if !tt.providerOnly {
				if err != nil {
					t.Fatalf("AddPolicy error = %v, want the rule replaced", err)
				}
				rules := client.policy.Properties.Policy.Rules
				if len(rules) != 1 {
					t.Fatalf("%d rules after the replacement, want 1", len(rules))
				}
				if got, want := asJSON(t, rules[0].Definition.Actions), asJSON(t, &tt.actions); got != want {
					t.Errorf("actions after the replacement = %s, want %s", got, want)
				}
				return
			}
			if !errors.Is(err, common.ErrProviderOnlyPolicy) {
				t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
			}
			if now := asJSON(t, client.policy.Properties.Policy.Rules); now != before {
				t.Errorf("rules = %s, want them unchanged: %s", now, before)
			}
		})
	}
}

// TestAzure_AddPolicy_RefusesProviderOnlyPolicy: a policy that another store
// gave for a rule it does not state in full makes no rule here, also when the
// account has none of its name.
func TestAzure_AddPolicy_RefusesProviderOnlyPolicy(t *testing.T) {
	client := &mockManagementPoliciesClient{}
	store := &Azure{containerName: "box", mgmtClient: client}
	policy := common.LifecyclePolicy{ID: "tagged", Retention: 24 * time.Hour, Action: actionDelete}
	providerrule.Mark(&policy)
	if err := store.AddPolicy(policy); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy = %v, want ErrProviderOnlyPolicy", err)
	}
	if client.policy != nil {
		t.Errorf("the account has the management policy %s, want none", asJSON(t, client.policy))
	}
}

// TestAzure_LifecycleRules_NamesUnlistedRules: an enabled rule of the container
// that no policy can stand for is named as one only Azure can apply. A disabled
// rule and one of another container are not.
func TestAzure_LifecycleRules_NamesUnlistedRules(t *testing.T) {
	block, days, off := "blockBlob", float32(7), false
	rule := func(name, prefix string, enabled *bool) *armstorage.ManagementPolicyRule {
		return &armstorage.ManagementPolicyRule{
			Name: &name, Enabled: enabled,
			Definition: &armstorage.ManagementPolicyDefinition{
				Filters: &armstorage.ManagementPolicyFilter{BlobTypes: []*string{&block}, PrefixMatch: []*string{&prefix}},
				Actions: &armstorage.ManagementPolicyAction{Snapshot: &armstorage.ManagementPolicySnapShot{
					Delete: &armstorage.DateAfterCreation{DaysAfterCreationGreaterThan: &days}}},
			},
		}
	}
	store := &Azure{containerName: "box", mgmtClient: &mockManagementPoliciesClient{policy: &armstorage.ManagementPolicy{
		Properties: &armstorage.ManagementPolicyProperties{Policy: &armstorage.ManagementPolicySchema{
			Rules: []*armstorage.ManagementPolicyRule{rule("snapshots", "box/logs/", nil), rule("off", "box/logs/", &off), rule("other", "crate/logs/", nil)},
		}},
	}}}
	policies, providerOnly, err := store.lifecycleRules()
	if want := []string{"snapshots"}; err != nil || len(policies) != 0 || !slices.Equal(providerOnly, want) {
		t.Errorf("lifecycleRules = %+v, %q, %v, want no policy and %q", policies, providerOnly, err, want)
	}
}

// TestAzure_PassLeavesProviderRule: a pass does not delete by a rule that also
// acts on snapshots, also not through a type that embeds or hides the store.
func TestAzure_PassLeavesProviderRule(t *testing.T) {
	block, days := "blockBlob", float32(30)
	rule := func(name, prefix string, snapshot *armstorage.ManagementPolicySnapShot) *armstorage.ManagementPolicyRule {
		return &armstorage.ManagementPolicyRule{Name: &name, Definition: &armstorage.ManagementPolicyDefinition{
			Filters: &armstorage.ManagementPolicyFilter{BlobTypes: []*string{&block}, PrefixMatch: []*string{&prefix}},
			Actions: &armstorage.ManagementPolicyAction{Snapshot: snapshot, BaseBlob: &armstorage.ManagementPolicyBaseBlob{
				Delete: &armstorage.DateAfterModification{DaysAfterModificationGreaterThan: &days}}},
		}}
	}
	snapshot := &armstorage.ManagementPolicySnapShot{Delete: &armstorage.DateAfterCreation{DaysAfterCreationGreaterThan: &days}}
	store := &Azure{containerName: "box", mgmtClient: &mockManagementPoliciesClient{policy: &armstorage.ManagementPolicy{
		Properties: &armstorage.ManagementPolicyProperties{Policy: &armstorage.ManagementPolicySchema{
			Rules: []*armstorage.ManagementPolicyRule{rule("snapshots", "box/keep/", snapshot), rule("plain", "box/logs/", nil)},
		}},
	}}}
	lifecycletest.LeavesProviderRule(t, "snapshots", map[string]common.Storage{
		"store": store, "embedded": struct{ *Azure }{store},
	})
}
