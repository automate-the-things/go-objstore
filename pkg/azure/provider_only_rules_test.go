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
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

// sendBack is a policy as a client returns it: the ProviderOnly mark is on no
// wire message.
func sendBack(p common.LifecyclePolicy) common.LifecyclePolicy {
	p.ProviderOnly = false
	return p
}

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
			policies, err := store.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if len(policies) != 1 || policies[0].ProviderOnly != tt.providerOnly {
				t.Fatalf("policies = %+v, want one with ProviderOnly = %v", policies, tt.providerOnly)
			}
			err = store.AddPolicy(sendBack(policies[0]))
			if !tt.providerOnly {
				if err != nil {
					t.Fatalf("AddPolicy error = %v, want the rule replaced", err)
				}
				if n := len(client.policy.Properties.Policy.Rules); n != 1 {
					t.Errorf("%d rules after the replacement, want 1", n)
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
