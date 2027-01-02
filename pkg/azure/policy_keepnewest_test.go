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
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestAddPolicy_RefusesKeepNewest: the provider expires single objects by age,
// so a policy that keeps whole backup sets sends no rule.
func TestAddPolicy_RefusesKeepNewest(t *testing.T) {
	s := &Azure{
		mgmtClient:     &mockManagementPoliciesClient{},
		subscriptionID: "sub",
		resourceGroup:  "rg",
		accountName:    "acct",
		containerName:  "container",
	}
	policy := common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: 48 * time.Hour, Action: "delete", KeepNewest: 1}
	err := s.AddPolicy(policy)
	if !errors.Is(err, common.ErrNotSupported) || !errors.Is(err, common.ErrInvalidPolicy) {
		t.Errorf("AddPolicy() = %v, want ErrNotSupported and ErrInvalidPolicy", err)
	}
	if err != nil && !strings.Contains(err.Error(), "azure backend") {
		t.Errorf("AddPolicy() = %v, want the name of the backend", err)
	}
	policy.KeepNewest = -1
	if err := s.AddPolicy(policy); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("AddPolicy() with a negative count = %v, want ErrInvalidArgument", err)
	}
	if held, err := s.GetPolicies(); err != nil || len(held) != 0 {
		t.Errorf("GetPolicies() = %+v, %v, want none", held, err)
	}
}
