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
	"context"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

// TestAzure_GetPolicies_ConditionsStayWithProvider: a rule that reaches this
// container is returned, but only one that a single prefix below exactly this
// container and an age since modification state in full may be applied by a
// manual pass.
func TestAzure_GetPolicies_ConditionsStayWithProvider(t *testing.T) {
	list := func(values ...string) []*string {
		out := make([]*string, len(values))
		for i := range values {
			out[i] = &values[i]
		}
		return out
	}
	days := func(d float32) *float32 { return &d }
	partOfSecond := days(1.00001) // 24 hours and about 0.87 seconds
	off := false
	block := list("blockBlob")
	week := armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(7)}
	tests := []struct {
		name        string
		filters     *armstorage.ManagementPolicyFilter
		after       armstorage.DateAfterModification
		enabled     *bool
		listed      bool
		enforceable bool
		prefix      string
		retention   time.Duration
	}{
		{name: "one prefix", after: week, listed: true, enforceable: true, prefix: "logs/", retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/logs/")}},
		{name: "whole container", after: week, listed: true, enforceable: true, retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "part of a day", listed: true, enforceable: true, retention: 36 * time.Hour,
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(1.5)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "one day", listed: true, enforceable: true, retention: 24 * time.Hour,
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(1)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		// 1.1 is a little more as a float32, and 1.3 a little less.
		{name: "whole seconds above the days", listed: true, enforceable: true, retention: 95040 * time.Second,
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(1.1)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "whole seconds below the days", listed: true, enforceable: true, retention: 112320 * time.Second,
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(1.3)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "part of a second", listed: true, retention: time.Duration(float64(*partOfSecond) * float64(24*time.Hour)),
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: partOfSecond},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "less than a day", listed: true, retention: 12 * time.Hour,
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(0.5)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "no filters", after: week, listed: true, retention: 7 * 24 * time.Hour},
		{name: "every container", after: week, listed: true, retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block}},
		{name: "every container whose name starts so", after: week, listed: true, retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box")}},
		{name: "another container", after: week,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("other/")}},
		{name: "more prefixes", after: week, listed: true, prefix: "logs/", retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/logs/", "box/tmp/")}},
		{name: "another container first", after: week, listed: true, prefix: "logs/", retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("other/", "box/logs/")}},
		{name: "index tags", after: week, listed: true, retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/"),
				BlobIndexMatch: []*armstorage.TagFilter{{}}}},
		{name: "append blobs", after: week, listed: true, retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: list("appendBlob"), PrefixMatch: list("box/")}},
		{name: "more blob types", after: week, listed: true, retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: list("blockBlob", "appendBlob"), PrefixMatch: list("box/")}},
		{name: "a second age", listed: true, retention: 7 * 24 * time.Hour,
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(7), DaysAfterLastTierChangeGreaterThan: days(30)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "age since last access",
			after:   armstorage.DateAfterModification{DaysAfterLastAccessTimeGreaterThan: days(7)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "more days than a duration holds", listed: true,
			after:   armstorage.DateAfterModification{DaysAfterModificationGreaterThan: days(1e9)},
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
		{name: "disabled", after: week, enabled: &off, listed: true, retention: 7 * 24 * time.Hour,
			filters: &armstorage.ManagementPolicyFilter{BlobTypes: block, PrefixMatch: list("box/")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name := "r"
			a := &Azure{containerName: "box", mgmtClient: &mockManagementPoliciesClient{policy: &armstorage.ManagementPolicy{
				Properties: &armstorage.ManagementPolicyProperties{Policy: &armstorage.ManagementPolicySchema{
					Rules: []*armstorage.ManagementPolicyRule{{
						Name:    &name,
						Enabled: tt.enabled,
						Definition: &armstorage.ManagementPolicyDefinition{
							Filters: tt.filters,
							Actions: &armstorage.ManagementPolicyAction{
								BaseBlob: &armstorage.ManagementPolicyBaseBlob{Delete: &tt.after},
							},
						},
					}},
				}},
			}}}
			policies, err := a.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if got := len(policies) == 1; got != tt.listed {
				t.Fatalf("policies = %+v, want listed = %v", policies, tt.listed)
			}
			if tt.listed && (policies[0].Prefix != tt.prefix || policies[0].Retention != tt.retention) {
				t.Errorf("prefix, retention = %q, %v, want %q, %v",
					policies[0].Prefix, policies[0].Retention, tt.prefix, tt.retention)
			}
			held, providerOnly, err := a.lifecycleRules()
			if err != nil {
				t.Fatal(err)
			}
			if got := len(common.EnforceablePolicies(context.Background(), held)) == 1 && len(providerOnly) == 0; got != tt.enforceable {
				t.Errorf("enforceable = %v, want %v: %+v", got, tt.enforceable, policies)
			}
		})
	}
}
