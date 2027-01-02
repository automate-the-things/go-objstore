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
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestPolicyRequests_ParamsLimit: the params of a policy request may have 1 MiB.
// One byte more is refused and changes nothing, also when the bytes are in a
// field that the method does not read.
func TestPolicyRequests_ParamsLimit(t *testing.T) {
	const limit = 1 << 20
	for method, fields := range map[string]string{
		MethodAddPolicy:     `"id":"new","prefix":"a/","retention_seconds":3600,"action":"delete"`,
		MethodRemovePolicy:  `"id":"p"`,
		MethodGetPolicies:   `"limit":1`,
		MethodApplyPolicies: `"limit":1`,
	} {
		for size, accepted := range map[int]bool{limit: true, limit + 1: false} {
			storage := memory.New()
			if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "b/", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			frame := "{" + fields + `,"note":""}`
			params := strings.Replace(frame, `"note":"`, `"note":"`+strings.Repeat("x", size-len(frame)), 1)
			resp := createTestHandler(t, storage).Handle(context.Background(), &Request{
				JSONRPC: jsonRPCVersion, Method: method, Params: json.RawMessage(params), ID: 1,
			})
			if accepted {
				if resp.Error != nil {
					t.Errorf("%s with %d bytes: error = %+v, want none", method, len(params), resp.Error)
				}
				continue
			}
			if resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams || !strings.Contains(resp.Error.Message, "at most 1 MiB") {
				t.Errorf("%s with %d bytes: error = %+v, want invalid params naming the limit", method, len(params), resp.Error)
			}
			if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
				t.Errorf("%s with %d bytes: policies = %+v, %v, want p alone", method, len(params), got, err)
			}
		}
	}
}
