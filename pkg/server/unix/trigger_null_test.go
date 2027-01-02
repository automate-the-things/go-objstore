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
	"encoding/json"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestTriggerReplicationNull sends a trigger that is null or names a null
// policy. Neither may run the policies.
func TestTriggerReplicationNull(t *testing.T) {
	for _, params := range []string{`null`, `{"id":null}`} {
		t.Run(params, func(t *testing.T) {
			storage := NewMockReplicableStorage()
			storage.replMgr.policies["p"] = common.ReplicationPolicy{ID: "p", Enabled: true}
			status := &MockReplicationStatus{}
			storage.replMgr.statuses["p"] = status
			handler := createTestHandlerWithReplication(t, storage)

			var req Request
			body := `{"jsonrpc":"2.0","method":"trigger_replication","id":1,"params":` + params + `}`
			if err := json.Unmarshal([]byte(body), &req); err != nil {
				t.Fatal(err)
			}
			resp := handler.Handle(t.Context(), &req)
			if resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams {
				t.Errorf("answer = %+v, want the error for invalid parameters", resp)
			}
			if status.SyncCount != 0 {
				t.Errorf("%d syncs, want none", status.SyncCount)
			}
		})
	}
}
