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
	"encoding/json"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// keepNewestParams are add_policy parameters, without the closing brace, for a
// five-day policy on the sets under db/.
const keepNewestParams = `{"id":"keep","prefix":"db/","retention_seconds":432000,"action":"delete"`

// newKeepNewestHandler is a handler on a local store.
func newKeepNewestHandler(t *testing.T) (*Handler, common.Storage) {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	return createTestHandler(t, store), store
}

func callPolicies(t *testing.T, handler *Handler, method, params string) *Response {
	t.Helper()
	return handler.Handle(t.Context(), &Request{
		JSONRPC: jsonRPCVersion, Method: method, Params: json.RawMessage(params), ID: 1,
	})
}

// listOnePolicy returns the JSON of the only policy the server lists.
func listOnePolicy(t *testing.T, handler *Handler) string {
	t.Helper()
	resp := callPolicies(t, handler, MethodGetPolicies, "{}")
	if resp.Error != nil {
		t.Fatalf("list: %+v", resp.Error)
	}
	data, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var listed []json.RawMessage
	if err := json.Unmarshal(data, &listed); err != nil || len(listed) != 1 {
		t.Fatalf("list: %v, %s, want one policy", err, data)
	}
	return string(listed[0])
}

// TestHandleAddPolicy_KeepNewestRoundTrip: the count reaches the store and the
// listing, a listed policy that is added again keeps it, and a policy without
// the setting is listed without the field.
func TestHandleAddPolicy_KeepNewestRoundTrip(t *testing.T) {
	handler, store := newKeepNewestHandler(t)
	params := keepNewestParams + `,"keep_newest":3}`
	for range 2 {
		if resp := callPolicies(t, handler, MethodAddPolicy, params); resp.Error != nil {
			t.Fatalf("add: %+v", resp.Error)
		}
		if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
			t.Fatalf("policies = %+v, %v, want one that keeps 3", held, err)
		}
		if params = listOnePolicy(t, handler); !strings.Contains(params, `"keep_newest":3`) {
			t.Fatalf("listed policy = %s, want keep_newest 3", params)
		}
	}
	if resp := callPolicies(t, handler, MethodAddPolicy, keepNewestParams+`,"keep_newest":0}`); resp.Error != nil {
		t.Fatalf("add: %+v", resp.Error)
	}
	if listed := listOnePolicy(t, handler); strings.Contains(listed, "keep_newest") {
		t.Errorf("listed policy = %s, want no keep_newest", listed)
	}
}

// TestHandleAddPolicy_RefusesBadKeepNewest: a refused policy leaves the held one
// as it is.
func TestHandleAddPolicy_RefusesBadKeepNewest(t *testing.T) {
	handler, store := newKeepNewestHandler(t)
	if resp := callPolicies(t, handler, MethodAddPolicy, keepNewestParams+`,"keep_newest":3}`); resp.Error != nil {
		t.Fatalf("add: %+v", resp.Error)
	}
	const reason = "keep_newest must be a whole number"
	for name, tc := range map[string]struct{ params, want string }{
		"negative":         {keepNewestParams + `,"keep_newest":-1}`, reason},
		"fraction":         {keepNewestParams + `,"keep_newest":1.5}`, reason},
		"above the range":  {keepNewestParams + `,"keep_newest":2147483648}`, reason},
		"string":           {keepNewestParams + `,"keep_newest":"1"}`, reason},
		"null":             {keepNewestParams + `,"keep_newest":null}`, reason},
		"prefix not a dir": {`{"id":"keep","prefix":"db","retention_seconds":60,"action":"delete","keep_newest":1}`, ""},
		"overlap":          {`{"id":"other","prefix":"db/sub/","retention_seconds":60,"action":"delete","keep_newest":1}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			resp := callPolicies(t, handler, MethodAddPolicy, tc.params)
			if resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams || !strings.Contains(resp.Error.Message, tc.want) {
				t.Errorf("add: %+v, want invalid params with %q", resp.Error, tc.want)
			}
			if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
				t.Errorf("policies = %+v, %v, want the one that keeps 3", held, err)
			}
		})
	}
}
