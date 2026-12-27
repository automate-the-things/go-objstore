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
	"strings"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestPolicyRequests_RefuseBucket: a policy request that names a bucket is
// refused and changes nothing, since the bucket would be dropped and the
// request would act on the default store.
func TestPolicyRequests_RefuseBucket(t *testing.T) {
	storage := memory.New()
	if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Nanosecond, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := storage.PutWithContext(context.Background(), "a/1", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))
	for _, tc := range []struct{ method, params string }{
		{"objstore_add_policy", `{"id":"new","prefix":"","retention_seconds":60,"action":"delete","bucket":"photos"}`},
		{"objstore_add_policy", `{"id":"new","prefix":"","retention_seconds":60,"action":"delete","bucket":7}`},
		{"objstore_remove_policy", `{"id":"p","bucket":"photos"}`},
		{"objstore_get_policies", `{"bucket":"photos"}`},
		{"objstore_apply_policies", `{"bucket":"photos"}`},
		// A decoded map would keep only the last bucket.
		{"objstore_add_policy", `{"id":"new","prefix":"","retention_seconds":60,"action":"delete","bucket":"photos","bucket":""}`},
		{"objstore_remove_policy", `{"id":"p","bucket":"photos","bucket":null}`},
		{"objstore_get_policies", `{"bucket":"photos","bucket":""}`},
		{"objstore_apply_policies", `{"bucket":"photos","bucket":""}`},
		{"objstore_apply_policies", `{"bucket":"photos","bucket":null}`},
		{"objstore_apply_policies", `{"bucket":"photos","bucket":""},"arguments":{}`},
		{"objstore_apply_policies", `{},"arguments":{"bucket":"photos","bucket":""}`},
		{"objstore_apply_policies", `{"bucket":"photos"},"arguments":null`},
	} {
		// The params go in as raw JSON: a map holds no repeated name.
		params := json.RawMessage(`{"name":"` + tc.method + `","arguments":` + tc.params + `}`)
		_, err := handler.handleToolsCall(context.Background(), &params)
		var rpcErr *jsonrpc2.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeInvalidParams || !strings.Contains(rpcErr.Message, "bucket") {
			t.Errorf("%s %s: %v, want invalid params naming the bucket", tc.method, tc.params, err)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
		t.Errorf("policies = %+v, %v, want p alone", got, err)
	}
	if found, err := storage.Exists(context.Background(), "a/1"); err != nil || !found {
		t.Errorf("a/1 exists = %v, %v, want it kept", found, err)
	}
}

// TestToolsCall_AcceptsEmptyBucket: a single empty or null bucket names none,
// absent arguments are accepted, and the other tools keep their own rules for a
// bucket.
func TestToolsCall_AcceptsEmptyBucket(t *testing.T) {
	handler := NewRPCHandler(createTestServer(t, memory.New(), ModeStdio))
	for _, raw := range []string{
		`{"name":"objstore_get_policies"}`,
		`{"name":"objstore_get_policies","arguments":null}`,
		`{"name":"objstore_get_policies","arguments":{"bucket":""}}`,
		`{"name":"objstore_apply_policies","arguments":{"bucket":null}}`,
		`{"name":"objstore_list","arguments":{"bucket":"","bucket":""}}`,
	} {
		params := json.RawMessage(raw)
		if _, err := handler.handleToolsCall(context.Background(), &params); err != nil {
			t.Errorf("%s: %v, want no error", raw, err)
		}
	}
}
