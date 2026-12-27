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
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// callTool sends the arguments through the JSON-RPC handler, as a client does.
func callTool(t *testing.T, handler *RPCHandler, name string, args map[string]any) error {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	params := json.RawMessage(raw)
	_, err = handler.handleToolsCall(context.Background(), &params)
	return err
}

// TestPolicyTools_RefuseWrongTypes: a present argument of the wrong type is
// refused by name and changes no policy. A prefix read as absent would match
// every key of the store.
func TestPolicyTools_RefuseWrongTypes(t *testing.T) {
	storage := memory.New()
	stored := common.LifecyclePolicy{ID: "p", Prefix: "keep/", Retention: time.Hour, Action: "delete"}
	if err := storage.AddPolicy(stored); err != nil {
		t.Fatal(err)
	}
	want, err := storage.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))

	wrongString := []any{nil, 7, true, []string{"logs/"}, map[string]any{"a": "b"}}
	wrongObject := []any{nil, 7, true, "a", []string{"a"}, map[string]any{"path": 7}, map[string]any{"path": nil}}
	for _, tc := range []struct {
		tool, argument string
		wrong          []any
	}{
		{"objstore_add_policy", "id", wrongString},
		{"objstore_add_policy", "prefix", wrongString},
		{"objstore_add_policy", "action", wrongString},
		{"objstore_add_policy", "retention_seconds", []any{nil, "3600", true, []int{3600}}},
		{"objstore_add_policy", "destination_type", wrongString},
		{"objstore_add_policy", "destination_settings", wrongObject},
		{"objstore_remove_policy", "id", wrongString},
		{"objstore_get_policies", "prefix", wrongString},
	} {
		for _, wrong := range tc.wrong {
			args := map[string]any{"id": "p"}
			if tc.tool == "objstore_add_policy" {
				args = map[string]any{"id": "new", "prefix": "logs/", "action": "delete", "retention_seconds": 3600}
			}
			args[tc.argument] = wrong
			err := callTool(t, handler, tc.tool, args)
			var rpcErr *jsonrpc2.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeInvalidParams {
				t.Errorf("%s with %s %v: %v, want invalid params", tc.tool, tc.argument, wrong, err)
				continue
			}
			if !strings.Contains(rpcErr.Message, tc.argument) {
				t.Errorf("%s with %s %v: message %q does not name the argument", tc.tool, tc.argument, wrong, rpcErr.Message)
			}
			if got, err := storage.GetPolicies(); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s with %s %v: policies = %+v, %v, want %+v", tc.tool, tc.argument, wrong, got, err, want)
			}
		}
	}
}

// TestReplicationTools_RefuseWrongTypes: a source prefix read as absent would
// replicate the whole source, a policy ID would sync every policy, and an
// encryption setting would replicate in the clear.
func TestReplicationTools_RefuseWrongTypes(t *testing.T) {
	executor := createTestToolExecutor(t, memory.New())
	for _, tc := range []struct {
		tool, argument string
		wrong          any
	}{
		{"objstore_add_replication_policy", "source_prefix", nil},
		{"objstore_add_replication_policy", "source_prefix", []any{"logs/"}},
		{"objstore_add_replication_policy", "source_settings", map[string]any{"path": 7.0}},
		{"objstore_add_replication_policy", "destination_settings", "path"},
		{"objstore_add_replication_policy", "enabled", "true"},
		{"objstore_add_replication_policy", "replication_mode", 1.0},
		{"objstore_add_replication_policy", "encryption", true},
		{"objstore_add_replication_policy", "encryption", map[string]any{"source": "on"}},
		{"objstore_add_replication_policy", "encryption", map[string]any{"source": map[string]any{"enabled": "true"}}},
		{"objstore_trigger_replication", "policy_id", nil},
		{"objstore_trigger_replication", "policy_id", []any{"p"}},
	} {
		args := map[string]any{}
		if tc.tool == "objstore_add_replication_policy" {
			args = map[string]any{"id": "p", "source_backend": "local", "destination_backend": "local", "check_interval": 60.0}
		}
		args[tc.argument] = tc.wrong
		if _, err := executor.Execute(context.Background(), tc.tool, args); !errors.Is(err, ErrInvalidParameter) {
			t.Errorf("%s with %s %v: %v, want ErrInvalidParameter", tc.tool, tc.argument, tc.wrong, err)
		}
	}
}
