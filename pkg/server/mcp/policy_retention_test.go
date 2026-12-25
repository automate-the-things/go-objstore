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
	"fmt"
	"testing"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

func TestAddPolicy_RefusesBadRetention(t *testing.T) {
	storage := memory.New()
	handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))
	for _, action := range []string{"delete", "archive"} {
		for _, seconds := range []string{"0", "-1", "9223372037", "1e30"} {
			params := json.RawMessage(fmt.Sprintf(
				`{"name":"objstore_add_policy","arguments":{"id":"p","prefix":"a/","retention_seconds":%s,"action":%q,"destination_type":"local"}}`,
				seconds, action))
			_, err := handler.handleToolsCall(context.Background(), &params)
			var rpcErr *jsonrpc2.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeInvalidParams {
				t.Errorf("%s with %s seconds: %v, want invalid params", action, seconds, err)
			}
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}

func TestAddPolicy_BadRetentionErrors(t *testing.T) {
	storage := memory.New()
	executor := createTestToolExecutor(t, storage)
	for _, seconds := range []float64{0, -1, 1.5} {
		_, err := executor.Execute(context.Background(), "objstore_add_policy", map[string]any{
			"id": "p", "prefix": "a/", "action": "delete", "retention_seconds": seconds,
		})
		if !errors.Is(err, ErrRetentionMustNotBeNegative) {
			t.Errorf("%v seconds: %v, want ErrRetentionMustNotBeNegative", seconds, err)
		}
		if !errors.Is(err, common.ErrInvalidRetention) {
			t.Errorf("%v seconds: %v, want common.ErrInvalidRetention", seconds, err)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}

func TestGetPolicies_ReturnsSeconds(t *testing.T) {
	executor := createTestToolExecutor(t, memory.New())
	ctx := context.Background()
	if _, err := executor.Execute(ctx, "objstore_add_policy", map[string]any{
		"id": "p", "prefix": "a/", "action": "delete", "retention_seconds": float64(3600),
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := executor.Execute(ctx, "objstore_get_policies", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Policies []struct {
			RetentionSeconds int64 `json:"retention_seconds"`
		} `json:"policies"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Policies) != 1 || got.Policies[0].RetentionSeconds != 3600 {
		t.Errorf("get_policies = %s, want retention_seconds 3600", raw)
	}
}
