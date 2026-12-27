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
	"errors"
	"slices"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

// deleteRuleAccount returns the store of the container "backups" in an account
// with one rule, "expire", that deletes after a day what filters select.
func deleteRuleAccount(filters *armstorage.ManagementPolicyFilter) *Azure {
	rule := &armstorage.ManagementPolicyRule{
		Name: to.Ptr("expire"),
		Definition: &armstorage.ManagementPolicyDefinition{
			Filters: filters,
			Actions: &armstorage.ManagementPolicyAction{
				BaseBlob: &armstorage.ManagementPolicyBaseBlob{
					Delete: &armstorage.DateAfterModification{DaysAfterModificationGreaterThan: to.Ptr[float32](1)},
				},
			},
		},
	}
	return &Azure{
		containerName: "backups",
		mgmtClient: &mockManagementPoliciesClient{policy: &armstorage.ManagementPolicy{
			Properties: &armstorage.ManagementPolicyProperties{
				Policy: &armstorage.ManagementPolicySchema{Rules: []*armstorage.ManagementPolicyRule{rule}},
			},
		}},
	}
}

// TestAzure_GetPolicies_Prefixes has the prefix filters of a rule and the
// prefixes that must be listed for the container "backups".
func TestAzure_GetPolicies_Prefixes(t *testing.T) {
	match := func(prefixes ...string) *armstorage.ManagementPolicyFilter {
		return &armstorage.ManagementPolicyFilter{PrefixMatch: to.SliceOfPtrs(prefixes...)}
	}
	tests := []struct {
		name    string
		filters *armstorage.ManagementPolicyFilter
		want    []string
	}{
		{"first entry of another container", match("logs/app/", "backups/repo/"), []string{"repo/"}},
		{"two entries of this container", match("backups/a/", "backups/b/"), []string{"a/", "b/"}},
		{"container name with a slash", match("backups/"), []string{""}},
		{"container name alone", match("backups"), []string{""}},
		{"start of the container name", match("back"), []string{""}},
		{"empty entry", match(""), []string{""}},
		{"longer container name", match("backups2", "backups-old/repo/"), nil},
		{"no filter", nil, []string{""}},
		{"filter without prefixes", match(), []string{""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policies, err := deleteRuleAccount(tt.filters).GetPolicies()
			if err != nil {
				t.Fatalf("GetPolicies: %v", err)
			}
			var got []string
			for _, p := range policies {
				if p.ID != "expire" || p.Action != actionDelete {
					t.Errorf("policy = %+v, want ID expire and action delete", p)
				}
				got = append(got, p.Prefix)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("prefixes = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAzure_GetPolicies_NilPrefix has a prefix without a value, which cannot
// be listed, so it must be reported.
func TestAzure_GetPolicies_NilPrefix(t *testing.T) {
	a := deleteRuleAccount(&armstorage.ManagementPolicyFilter{PrefixMatch: []*string{nil}})
	if policies, err := a.GetPolicies(); !errors.Is(err, ErrUnreadableRule) {
		t.Fatalf("GetPolicies() = %v, %v, want ErrUnreadableRule", policies, err)
	}
}

// TestAzure_RemovePolicy_SeveralPrefixes removes a listed policy whose rule
// has several prefixes by its ID.
func TestAzure_RemovePolicy_SeveralPrefixes(t *testing.T) {
	a := deleteRuleAccount(&armstorage.ManagementPolicyFilter{PrefixMatch: to.SliceOfPtrs("backups/a/", "backups/b/")})
	policies, err := a.GetPolicies()
	if err != nil || len(policies) != 2 {
		t.Fatalf("GetPolicies() = %v, %v, want 2 policies", policies, err)
	}
	if err := a.RemovePolicy(policies[1].ID); err != nil {
		t.Fatalf("RemovePolicy: %v", err)
	}
	if policies, err = a.GetPolicies(); err != nil || len(policies) != 0 {
		t.Fatalf("GetPolicies() after the removal = %v, %v, want none", policies, err)
	}
}
