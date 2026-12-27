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
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

// namedRule is a delete rule of the container "box".
func namedRule(name *string) *armstorage.ManagementPolicyRule {
	days, block, prefix := float32(7), "blockBlob", "box/logs/"
	return &armstorage.ManagementPolicyRule{
		Name: name,
		Definition: &armstorage.ManagementPolicyDefinition{
			Filters: &armstorage.ManagementPolicyFilter{BlobTypes: []*string{&block}, PrefixMatch: []*string{&prefix}},
			Actions: &armstorage.ManagementPolicyAction{BaseBlob: &armstorage.ManagementPolicyBaseBlob{
				Delete: &armstorage.DateAfterModification{DaysAfterModificationGreaterThan: &days},
			}},
		},
	}
}

func accountRules(rules ...*armstorage.ManagementPolicyRule) *armstorage.ManagementPolicy {
	return &armstorage.ManagementPolicy{Properties: &armstorage.ManagementPolicyProperties{
		Policy: &armstorage.ManagementPolicySchema{Rules: rules},
	}}
}

// TestAzure_PolicyReadError: a management policy that could not be read is not
// an empty one. Each call returns the error, and the account keeps its rules.
func TestAzure_PolicyReadError(t *testing.T) {
	tests := []struct {
		name   string
		getErr error
	}{
		{"throttled", &azcore.ResponseError{StatusCode: http.StatusTooManyRequests, ErrorCode: "TooManyRequests"}},
		{"forbidden", &azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "AuthorizationFailed"}},
		{"no such account", &azcore.ResponseError{StatusCode: http.StatusNotFound, ErrorCode: "ResourceNotFound"}},
		{"canceled", context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name := "kept"
			client := &mockManagementPoliciesClient{policy: accountRules(namedRule(&name)), getErr: tt.getErr}
			store := &Azure{containerName: "box", mgmtClient: client}
			before := asJSON(t, client.policy)

			err := store.AddPolicy(common.LifecyclePolicy{ID: "new", Prefix: "tmp/", Retention: 24 * time.Hour, Action: "delete"})
			if !errors.Is(err, tt.getErr) {
				t.Errorf("AddPolicy error = %v, want %v", err, tt.getErr)
			}
			if err := store.RemovePolicy("kept"); !errors.Is(err, tt.getErr) {
				t.Errorf("RemovePolicy error = %v, want %v", err, tt.getErr)
			}
			if policies, err := store.GetPolicies(); !errors.Is(err, tt.getErr) {
				t.Errorf("GetPolicies = %+v, %v, want the error %v", policies, err, tt.getErr)
			}
			if now := asJSON(t, client.policy); now != before {
				t.Errorf("management policy = %s, want it unchanged: %s", now, before)
			}
		})
	}
}

// TestAzure_NoManagementPolicy: the answer that there is no management policy,
// also when it is wrapped, is an empty configuration.
func TestAzure_NoManagementPolicy(t *testing.T) {
	client := &mockManagementPoliciesClient{getErr: fmt.Errorf("get: %w", errTestPolicyNotFound)}
	store := &Azure{containerName: "box", mgmtClient: client}
	if policies, err := store.GetPolicies(); err != nil || len(policies) != 0 {
		t.Errorf("GetPolicies = %+v, %v, want none", policies, err)
	}
	if err := store.RemovePolicy("r"); err != nil {
		t.Errorf("RemovePolicy error = %v", err)
	}
	if err := store.AddPolicy(common.LifecyclePolicy{ID: "r", Retention: 24 * time.Hour, Action: "delete"}); err != nil {
		t.Fatalf("AddPolicy error = %v", err)
	}
	if n := len(client.policy.Properties.Policy.Rules); n != 1 {
		t.Errorf("%d rules, want 1", n)
	}
}

// TestAzure_RemovePolicy_KeepsUnnamedRule: a rule without a name stays when
// another one is removed.
func TestAzure_RemovePolicy_KeepsUnnamedRule(t *testing.T) {
	name := "gone"
	client := &mockManagementPoliciesClient{policy: accountRules(namedRule(nil), namedRule(&name))}
	store := &Azure{containerName: "box", mgmtClient: client}
	if err := store.RemovePolicy("gone"); err != nil {
		t.Fatal(err)
	}
	if client.policy == nil || len(client.policy.Properties.Policy.Rules) != 1 ||
		client.policy.Properties.Policy.Rules[0].Name != nil {
		t.Errorf("management policy = %s, want the rule without a name", asJSON(t, client.policy))
	}
}
