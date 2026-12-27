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
	handler := createTestHandler(t, storage)
	for _, tc := range []struct{ method, params string }{
		{MethodAddPolicy, `{"id":"new","prefix":"","retention_seconds":60,"action":"delete","bucket":"photos"}`},
		{MethodAddPolicy, `{"id":"new","prefix":"","retention_seconds":60,"action":"delete","bucket":7}`},
		{MethodRemovePolicy, `{"id":"p","bucket":"photos"}`},
		{MethodGetPolicies, `{"bucket":"photos"}`},
		{MethodApplyPolicies, `{"bucket":"photos"}`},
	} {
		resp := handler.Handle(context.Background(), &Request{
			JSONRPC: jsonRPCVersion, Method: tc.method, Params: json.RawMessage(tc.params), ID: 1,
		})
		if resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams || !strings.Contains(resp.Error.Message, "bucket") {
			t.Errorf("%s %s: error = %+v, want invalid params naming the bucket", tc.method, tc.params, resp.Error)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
		t.Errorf("policies = %+v, %v, want p alone", got, err)
	}
	if found, err := storage.Exists(context.Background(), "a/1"); err != nil || !found {
		t.Errorf("a/1 exists = %v, %v, want it kept", found, err)
	}
}
