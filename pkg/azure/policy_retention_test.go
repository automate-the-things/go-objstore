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
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestAddPolicy_RefusesBadRetention checks that a refused policy leaves the
// stored policy with the same ID unchanged.
func TestAddPolicy_RefusesBadRetention(t *testing.T) {
	s := &Azure{
		mgmtClient:     &mockManagementPoliciesClient{},
		subscriptionID: "sub",
		resourceGroup:  "rg",
		accountName:    "acct",
		containerName:  "container",
	}
	const want = 48 * time.Hour
	if err := s.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: want, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"delete", "archive"} {
		for _, retention := range []time.Duration{0, -time.Hour} {
			err := s.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: retention, Action: action})
			if !errors.Is(err, common.ErrInvalidRetention) {
				t.Errorf("AddPolicy(%s, %v) error = %v, want ErrInvalidRetention", action, retention, err)
			}
		}
	}
	got, err := s.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "p" || got[0].Retention != want || got[0].Action != "delete" {
		t.Errorf("policies = %+v, want the first policy unchanged", got)
	}
}
