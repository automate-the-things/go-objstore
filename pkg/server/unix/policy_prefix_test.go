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

	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestAddPolicy_RefusesNullPrefix: a null prefix is refused, since it would be
// read as "", which covers every object. A missing prefix and an empty one
// still add a policy for every object.
func TestAddPolicy_RefusesNullPrefix(t *testing.T) {
	const rest = `"retention_seconds":60,"action":"delete"}`
	for _, tc := range []struct {
		name, params string
		refused      bool
		prefix       string
	}{
		{"null", `{"id":"p","prefix":null,` + rest, true, ""},
		{"null under another case", `{"id":"p","Prefix":null,` + rest, true, ""},
		{"null after a value", `{"id":"p","prefix":"logs/","prefix":null,` + rest, true, ""},
		{"number", `{"id":"p","prefix":7,` + rest, true, ""},
		{"missing", `{"id":"p",` + rest, false, ""},
		{"empty", `{"id":"p","prefix":"",` + rest, false, ""},
		{"set", `{"id":"p","prefix":"logs/",` + rest, false, "logs/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := memory.New()
			resp := createTestHandler(t, storage).Handle(context.Background(), &Request{
				JSONRPC: jsonRPCVersion, Method: MethodAddPolicy, Params: json.RawMessage(tc.params), ID: 1,
			})
			got, err := storage.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if tc.refused {
				if resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams {
					t.Fatalf("error = %+v, want invalid params", resp.Error)
				}
				if strings.HasPrefix(tc.name, "null") && resp.Error.Message != errNullPrefix.Error() {
					t.Errorf("message = %q, want %q", resp.Error.Message, errNullPrefix)
				}
				if len(got) != 0 {
					t.Errorf("policies = %+v, want none", got)
				}
				return
			}
			if resp.Error != nil {
				t.Fatalf("error = %+v, want none", resp.Error)
			}
			if len(got) != 1 || got[0].Prefix != tc.prefix {
				t.Errorf("policies = %+v, want one with prefix %q", got, tc.prefix)
			}
		})
	}
}
