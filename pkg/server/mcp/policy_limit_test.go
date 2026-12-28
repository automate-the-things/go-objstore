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

// policyArgumentsLimit is the largest size of the arguments of a policy tool.
const policyArgumentsLimit = 1 << 20

// argumentsOfSize returns a JSON object of size bytes with fields and a note
// that fills it up.
func argumentsOfSize(fields string, size int) string {
	frame := "{" + fields + `,"note":"`
	return frame + strings.Repeat("x", size-len(frame)-len(`"}`)) + `"}`
}

// TestPolicyTools_ArgumentsLimit: the arguments of a policy tool may have 1 MiB.
// One byte more is refused and changes nothing, also when the bytes are in a
// field that the tool does not read.
func TestPolicyTools_ArgumentsLimit(t *testing.T) {
	for tool, fields := range map[string]string{
		toolAddPolicy:     `"id":"new","prefix":"a/","retention_seconds":3600,"action":"delete"`,
		toolRemovePolicy:  `"id":"p"`,
		toolGetPolicies:   `"limit":1`,
		toolApplyPolicies: `"limit":1`,
	} {
		for size, accepted := range map[int]bool{policyArgumentsLimit: true, policyArgumentsLimit + 1: false} {
			storage := memory.New()
			if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "b/", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))
			params := json.RawMessage(`{"name":"` + tool + `","arguments":` + argumentsOfSize(fields, size) + `}`)
			_, err := handler.handleToolsCall(context.Background(), &params)
			if accepted {
				if err != nil {
					t.Errorf("%s with %d bytes: %v, want no error", tool, size, err)
				}
				continue
			}
			var rpcErr *jsonrpc2.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeInvalidParams || !strings.Contains(rpcErr.Message, "at most 1 MiB") {
				t.Errorf("%s with %d bytes: %v, want invalid params naming the limit", tool, size, err)
			}
			if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
				t.Errorf("%s with %d bytes: policies = %+v, %v, want p alone", tool, size, got, err)
			}
		}
	}
}

// TestPolicyTools_RepeatedArguments: a policy call with more than one arguments
// entry is refused and changes nothing. The entries are merged, so each could
// pass the checks that the merged arguments do not.
func TestPolicyTools_RepeatedArguments(t *testing.T) {
	const add = `"id":"new","prefix":"a/","retention_seconds":3600,"action":"delete"`
	half := strings.Repeat("x", policyArgumentsLimit/2+1)
	for _, tc := range []struct{ name, tool, arguments string }{
		{"over the limit together", toolAddPolicy, `{"note":"` + half + `"},"arguments":{` + add + `,"more":"` + half + `"}`},
		{"one bucket in each", toolAddPolicy, `{"bucket":""},"arguments":{` + add + `,"bucket":""}`},
		{"other case of the name", toolAddPolicy, `{"id":"other"},"Arguments":{` + add + `}`},
		{"null first", toolAddPolicy, `null,"arguments":{` + add + `}`},
		{"null last", toolGetPolicies, `{"limit":1},"arguments":null`},
		{"null twice", toolApplyPolicies, `null,"arguments":null`},
		{"null in between", toolRemovePolicy, `{"id":"other"},"arguments":null,"arguments":{"id":"p"}`},
		{"empty objects", toolApplyPolicies, `{},"arguments":{}`},
		{"bucket in the first", toolApplyPolicies, `{"bucket":"photos"},"arguments":{}`},
		{"bucket in the last", toolApplyPolicies, `{},"arguments":{"bucket":"photos"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := memory.New()
			if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "b/", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))
			params := json.RawMessage(`{"name":"` + tc.tool + `","arguments":` + tc.arguments + `}`)
			_, err := handler.handleToolsCall(context.Background(), &params)
			var rpcErr *jsonrpc2.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeInvalidParams || !strings.Contains(rpcErr.Message, "one arguments object") {
				t.Errorf("%s: %v, want invalid params naming the one arguments object", tc.tool, err)
			}
			if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
				t.Errorf("policies = %+v, %v, want p alone", got, err)
			}
		})
	}
}

// TestToolsCall_OtherToolsMergeRepeatedArguments: the rule of one arguments
// entry holds for the policy tools alone.
func TestToolsCall_OtherToolsMergeRepeatedArguments(t *testing.T) {
	storage := memory.New()
	handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))
	params := json.RawMessage(`{"name":"objstore_put","arguments":{"key":"merged"},"arguments":{"data":"eHh4"}}`)
	if _, err := handler.handleToolsCall(context.Background(), &params); err != nil {
		t.Fatalf("objstore_put: %v, want no error", err)
	}
	if found, err := storage.Exists(context.Background(), "merged"); err != nil || !found {
		t.Errorf("merged exists = %v, %v, want it stored", found, err)
	}
}

// TestToolsCall_OtherToolsAboveThePolicyLimit: the limit holds for the policy
// tools alone.
func TestToolsCall_OtherToolsAboveThePolicyLimit(t *testing.T) {
	storage := memory.New()
	handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))
	params := json.RawMessage(`{"name":"objstore_put","arguments":` + argumentsOfSize(`"key":"large","data":"eHh4"`, 2*policyArgumentsLimit) + `}`)
	if _, err := handler.handleToolsCall(context.Background(), &params); err != nil {
		t.Fatalf("objstore_put: %v, want no error", err)
	}
	if found, err := storage.Exists(context.Background(), "large"); err != nil || !found {
		t.Errorf("large exists = %v, %v, want it stored", found, err)
	}
}
