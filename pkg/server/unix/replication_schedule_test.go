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
	"reflect"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// addPolicyWithSchedule sends add_replication_policy with the given schedule.
func addPolicyWithSchedule(t *testing.T, handler *Handler, id, schedule string) *Response {
	t.Helper()
	params, err := json.Marshal(ReplicationPolicyParams{
		ID:              id,
		SourcePrefix:    "src/",
		DestinationType: "local",
		Enabled:         true,
		Schedule:        schedule,
	})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return handler.Handle(context.Background(), &Request{
		JSONRPC: jsonRPCVersion, Method: MethodAddReplPolicy, Params: params, ID: 1,
	})
}

func listPolicies(t *testing.T, storage *MockReplicableStorage) []common.ReplicationPolicy {
	t.Helper()
	mgr, err := storage.GetReplicationManager()
	if err != nil {
		t.Fatalf("get replication manager: %v", err)
	}
	policies, err := mgr.GetPolicies()
	if err != nil {
		t.Fatalf("get policies: %v", err)
	}
	return policies
}

func TestAddReplicationPolicyRefusesWrongSchedule(t *testing.T) {
	for _, schedule := range []string{"not-a-duration", "5", "-1h", " "} {
		t.Run(schedule, func(t *testing.T) {
			storage := NewMockReplicableStorage()
			handler := createTestHandlerWithReplication(t, storage)
			if resp := addPolicyWithSchedule(t, handler, "existing", "1h"); resp.Error != nil {
				t.Fatalf("add first policy: %+v", resp.Error)
			}
			before := listPolicies(t, storage)

			// A new policy, and an existing one that must not be replaced.
			for _, id := range []string{"new", "existing"} {
				resp := addPolicyWithSchedule(t, handler, id, schedule)
				if resp.Error == nil {
					t.Fatalf("policy %q: expected an error for schedule %q", id, schedule)
				}
				if resp.Error.Code != ErrCodeInvalidParams {
					t.Errorf("policy %q: error code = %d, want %d", id, resp.Error.Code, ErrCodeInvalidParams)
				}
			}

			if after := listPolicies(t, storage); !reflect.DeepEqual(before, after) {
				t.Errorf("policy list changed: before %+v, after %+v", before, after)
			}
		})
	}
}

func TestAddReplicationPolicyAcceptsSchedule(t *testing.T) {
	for schedule, want := range map[string]time.Duration{"": 0, "0s": 0, "90m": 90 * time.Minute} {
		t.Run(schedule, func(t *testing.T) {
			storage := NewMockReplicableStorage()
			handler := createTestHandlerWithReplication(t, storage)
			if resp := addPolicyWithSchedule(t, handler, "p", schedule); resp.Error != nil {
				t.Fatalf("unexpected error: %+v", resp.Error)
			}
			policies := listPolicies(t, storage)
			if len(policies) != 1 || policies[0].CheckInterval != want {
				t.Errorf("policies = %+v, want one with interval %v", policies, want)
			}
		})
	}
}
