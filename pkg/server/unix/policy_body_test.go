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

// TestPolicyRequests_RefuseBadParams: a policy request whose parameters are no
// JSON object, null among them, is refused and changes nothing. The request is
// decoded as the server decodes it from the socket.
func TestPolicyRequests_RefuseBadParams(t *testing.T) {
	for _, method := range []string{MethodAddPolicy, MethodRemovePolicy, MethodApplyPolicies} {
		for _, params := range []string{"null", `[{"bucket":"photos"}]`, `"p"`} {
			t.Run(method+" "+params, func(t *testing.T) {
				storage := memory.New()
				if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Nanosecond, Action: "delete"}); err != nil {
					t.Fatal(err)
				}
				if err := storage.PutWithContext(context.Background(), "a/1", strings.NewReader("x")); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Millisecond)

				var request Request
				if err := json.Unmarshal([]byte(`{"jsonrpc":"2.0","method":"`+method+`","params":`+params+`,"id":1}`), &request); err != nil {
					t.Fatal(err)
				}
				resp := createTestHandler(t, storage).Handle(context.Background(), &request)
				if resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams {
					t.Errorf("error = %+v, want invalid params", resp.Error)
				}
				if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
					t.Errorf("policies = %+v, %v, want p alone", got, err)
				}
				if found, err := storage.Exists(context.Background(), "a/1"); err != nil || !found {
					t.Errorf("a/1 exists = %v, %v, want it kept", found, err)
				}
			})
		}
	}
}
