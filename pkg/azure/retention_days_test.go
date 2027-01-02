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

package azure

import (
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestAddPolicy_RoundsRetentionUpToDays: the rule that is sent counts whole
// days and never acts earlier than the policy asks.
func TestAddPolicy_RoundsRetentionUpToDays(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		for _, tt := range []struct {
			retention time.Duration
			days      int64
		}{
			{time.Second, 1},
			{24 * time.Hour, 1},
			{36 * time.Hour, 2},
			{48 * time.Hour, 2},
			{48*time.Hour + 1, 3},
			{1<<63 - 1, 106752},
		} {
			t.Run(action+" after "+tt.retention.String(), func(t *testing.T) {
				client := &mockManagementPoliciesClient{}
				store := &Azure{mgmtClient: client, accountName: "acct", containerName: "box"}
				if err := store.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: tt.retention, Action: action}); err != nil {
					t.Fatal(err)
				}
				if client.policy == nil || len(client.policy.Properties.Policy.Rules) != 1 {
					t.Fatalf("management policy sent = %+v, want one rule", client.policy)
				}
				base := client.policy.Properties.Policy.Rules[0].Definition.Actions.BaseBlob
				after := base.Delete
				if action == "archive" {
					after = base.TierToArchive
				}
				if after == nil || after.DaysAfterModificationGreaterThan == nil || *after.DaysAfterModificationGreaterThan != float32(tt.days) {
					t.Errorf("age sent = %+v, want %d days", after, tt.days)
				}
			})
		}
	}
}
