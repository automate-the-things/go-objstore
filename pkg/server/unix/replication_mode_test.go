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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

// realReplicationStorage serves a real PersistentReplicationManager, so a
// policy added over the socket can be synced.
type realReplicationStorage struct {
	*MockReplicableStorage
	mgr common.ReplicationManager
}

func (s *realReplicationStorage) GetReplicationManager() (common.ReplicationManager, error) {
	return s.mgr, nil
}

// policyRequest builds a request whose params are the JSON form of params.
func policyRequest(t *testing.T, method string, params map[string]any) *Request {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return &Request{JSONRPC: "2.0", Method: method, Params: raw, ID: 1}
}

// decodeResult fails on an error response and decodes the result into out.
func decodeResult(t *testing.T, resp *Response, out any) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected error: %d %s", resp.Error.Code, resp.Error.Message)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
}

// TestReplicationModeSync checks that a policy added without a mode syncs
// from its source to its destination.
func TestReplicationModeSync(t *testing.T) {
	mgr, err := replication.NewPersistentReplicationManager(nil,
		filepath.Join(t.TempDir(), "policies.json"), 0, nil, nil,
		replication.WithClientLocalBackends(true))
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	objstore.Reset()
	err = objstore.Initialize(&objstore.FacadeConfig{
		Backends: map[string]common.Storage{"default": &realReplicationStorage{
			MockReplicableStorage: NewMockReplicableStorage(), mgr: mgr,
		}},
		DefaultBackend: "default",
	})
	if err != nil {
		t.Fatalf("initialize facade: %v", err)
	}
	t.Cleanup(objstore.Reset)
	handler := NewHandler("", &mockLogger{}, nil, nil)

	srcDir, dstDir := t.TempDir(), t.TempDir()
	ctx := context.Background()
	// The local backend writes the metadata file that a sync needs.
	source, err := factory.NewStorage("local", map[string]string{"path": srcDir}, common.Credentials{})
	if err != nil {
		t.Fatalf("new source storage: %v", err)
	}
	if err := source.PutWithContext(ctx, "a.txt", strings.NewReader("hello")); err != nil {
		t.Fatalf("put source object: %v", err)
	}

	resp := handler.handleAddReplicationPolicy(ctx, policyRequest(t, "add_replication_policy", map[string]any{
		"id":               "p1",
		"source_backend":   "local",
		"source_settings":  map[string]string{"path": srcDir},
		"destination_type": "local",
		"destination":      map[string]string{"path": dstDir},
		"schedule":         "1h",
		"enabled":          true,
	}))
	if resp.Error != nil {
		t.Fatalf("add policy: %d %s", resp.Error.Code, resp.Error.Message)
	}

	result, err := mgr.SyncPolicy(ctx, "p1")
	if err != nil {
		t.Fatalf("sync policy: %v", err)
	}
	if result.Synced != 1 || result.Failed != 0 {
		t.Fatalf("synced %d, failed %d, want 1 and 0; errors %v", result.Synced, result.Failed, result.Errors)
	}
	got, err := os.ReadFile(filepath.Join(dstDir, "a.txt"))
	if err != nil {
		t.Fatalf("read replicated file: %v", err)
	}
	if string(got) != "hello" {
		t.Errorf("replicated content = %q, want %q", got, "hello")
	}
}

// TestReplicationModeRoundTrip checks that both get methods return the mode
// and the source, and that an empty mode becomes transparent.
func TestReplicationModeRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, mode, want string }{
		{"opaque", "opaque", "opaque"},
		{"default", "", "transparent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := createTestHandlerWithReplication(t, NewMockReplicableStorage())
			ctx := context.Background()
			params := map[string]any{
				"id":               "p1",
				"source_backend":   "local",
				"source_settings":  map[string]string{"path": "/src"},
				"destination_type": "local",
				"destination":      map[string]string{"path": "/dst"},
				"schedule":         "1h",
				"enabled":          true,
			}
			if tc.mode != "" {
				params["replication_mode"] = tc.mode
			}
			var added map[string]string
			decodeResult(t, handler.handleAddReplicationPolicy(ctx,
				policyRequest(t, "add_replication_policy", params)), &added)

			var one map[string]any
			decodeResult(t, handler.handleGetReplicationPolicy(ctx,
				policyRequest(t, "get_replication_policy", map[string]any{"id": "p1"})), &one)
			var all []map[string]any
			decodeResult(t, handler.handleGetReplicationPolicies(ctx,
				policyRequest(t, "get_replication_policies", nil)), &all)
			if len(all) != 1 {
				t.Fatalf("got %d policies, want 1", len(all))
			}

			for method, policy := range map[string]map[string]any{
				"get_replication_policy":   one,
				"get_replication_policies": all[0],
			} {
				if policy["replication_mode"] != tc.want {
					t.Errorf("%s: replication_mode = %v, want %s", method, policy["replication_mode"], tc.want)
				}
				if policy["source_backend"] != "local" {
					t.Errorf("%s: source_backend = %v, want local", method, policy["source_backend"])
				}
				settings, _ := policy["source_settings"].(map[string]any)
				if settings["path"] != "/src" {
					t.Errorf("%s: source_settings = %v, want path /src", method, policy["source_settings"])
				}
			}
		})
	}
}

// TestReplicationModeInvalid checks that an unknown mode and a missing source
// backend are refused as invalid params.
func TestReplicationModeInvalid(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		value     any
		message   string
	}{
		{"unknown mode", "replication_mode", "bogus", "invalid replication_mode: must be 'transparent' or 'opaque'"},
		{"missing source backend", "source_backend", nil, "source_backend is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := createTestHandlerWithReplication(t, NewMockReplicableStorage())
			params := map[string]any{
				"id":               "p1",
				"source_backend":   "local",
				"destination_type": "local",
				"destination":      map[string]string{"path": "/dst"},
				"enabled":          true,
			}
			if tc.value == nil {
				delete(params, tc.key)
			} else {
				params[tc.key] = tc.value
			}
			resp := handler.handleAddReplicationPolicy(context.Background(),
				policyRequest(t, "add_replication_policy", params))
			if resp.Error == nil {
				t.Fatal("policy was accepted, want an error")
			}
			if resp.Error.Code != ErrCodeInvalidParams {
				t.Errorf("code = %d, want %d", resp.Error.Code, ErrCodeInvalidParams)
			}
			if resp.Error.Message != tc.message {
				t.Errorf("message = %q, want %q", resp.Error.Message, tc.message)
			}
		})
	}
}
