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
	"errors"
	"fmt"
	"testing"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

func TestExecuteAddPolicy_RefusesInvalidPolicy(t *testing.T) {
	storage := local.New()
	if err := storage.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	handler := NewRPCHandler(createTestServer(t, storage, ModeStdio))
	for name, policy := range map[string]string{
		"empty ID":       `"id":"","action":"delete"`,
		"unknown action": `"id":"p","action":"compress"`,
	} {
		params := json.RawMessage(fmt.Sprintf(
			`{"name":"objstore_add_policy","arguments":{"prefix":"a/","retention_seconds":3600,%s}}`, policy))
		_, err := handler.handleToolsCall(t.Context(), &params)
		var rpcErr *jsonrpc2.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeInvalidParams {
			t.Errorf("%s: %v, want invalid params", name, err)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}
