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

package mcp

import (
	"encoding/json"
	"testing"
)

// TestTriggerReplicationInvalidPolicy calls the trigger with arguments that its
// schema does not allow. None of them may run the policies.
func TestTriggerReplicationInvalidPolicy(t *testing.T) {
	for _, arguments := range []string{`null`, `{"policy_id":null}`, `{"policy_id":5}`} {
		t.Run(arguments, func(t *testing.T) {
			storage := NewMockStorageWithReplication()
			initTestFacade(t, storage)
			server, err := NewServer(&ServerConfig{Mode: ModeStdio, Backend: ""})
			if err != nil {
				t.Fatal(err)
			}
			params := json.RawMessage(`{"name":"objstore_trigger_replication","arguments":` + arguments + `}`)
			if _, err := NewRPCHandler(server).handleToolsCall(t.Context(), &params); err == nil {
				t.Error("no error")
			}
			if storage.repMgr.syncAllCalled {
				t.Error("every policy ran")
			}
		})
	}
}
