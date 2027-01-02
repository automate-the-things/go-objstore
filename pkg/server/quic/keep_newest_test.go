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

package quic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// keepNewestBody is an add-policy request, without the closing brace, for a
// five-day policy on the sets under db/.
const keepNewestBody = `{"id":"keep","prefix":"db/","retention_seconds":432000,"action":"delete"`

func sendPolicies(t *testing.T, handler *Handler, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, "/policies", strings.NewReader(body)))
	return w
}

// listOnePolicy returns the JSON of the only policy the server lists.
func listOnePolicy(t *testing.T, handler *Handler) string {
	t.Helper()
	w := sendPolicies(t, handler, http.MethodGet, "")
	var listed struct {
		Policies []json.RawMessage `json:"policies"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || w.Code != http.StatusOK || len(listed.Policies) != 1 {
		t.Fatalf("list: status %d, %v, body %s, want one policy", w.Code, err, w.Body)
	}
	return string(listed.Policies[0])
}

// TestHandleAddPolicy_KeepNewestRoundTrip: the count reaches the store and the
// listing, a listed policy that is added again keeps it, and a policy without
// the setting is listed without the field.
func TestHandleAddPolicy_KeepNewestRoundTrip(t *testing.T) {
	handler, store := setupTestHandler(t)
	body := keepNewestBody + `,"keep_newest":3}`
	for range 2 {
		if w := sendPolicies(t, handler, http.MethodPost, body); w.Code != http.StatusCreated {
			t.Fatalf("add: status %d, body %s", w.Code, w.Body)
		}
		if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
			t.Fatalf("policies = %+v, %v, want one that keeps 3", held, err)
		}
		if body = listOnePolicy(t, handler); !strings.Contains(body, `"keep_newest":3`) {
			t.Fatalf("listed policy = %s, want keep_newest 3", body)
		}
	}
	if w := sendPolicies(t, handler, http.MethodPost, keepNewestBody+`,"keep_newest":0}`); w.Code != http.StatusCreated {
		t.Fatalf("add: status %d, body %s", w.Code, w.Body)
	}
	if listed := listOnePolicy(t, handler); strings.Contains(listed, "keep_newest") {
		t.Errorf("listed policy = %s, want no keep_newest", listed)
	}
}

// TestHandleAddPolicy_RefusesBadKeepNewest: a refused policy leaves the held one
// as it is.
func TestHandleAddPolicy_RefusesBadKeepNewest(t *testing.T) {
	handler, store := setupTestHandler(t)
	if w := sendPolicies(t, handler, http.MethodPost, keepNewestBody+`,"keep_newest":3}`); w.Code != http.StatusCreated {
		t.Fatalf("add: status %d, body %s", w.Code, w.Body)
	}
	const reason = "keep_newest must be a whole number"
	for name, tc := range map[string]struct{ body, want string }{
		"negative":         {keepNewestBody + `,"keep_newest":-1}`, reason},
		"fraction":         {keepNewestBody + `,"keep_newest":1.5}`, reason},
		"above the range":  {keepNewestBody + `,"keep_newest":2147483648}`, reason},
		"string":           {keepNewestBody + `,"keep_newest":"1"}`, reason},
		"null":             {keepNewestBody + `,"keep_newest":null}`, reason},
		"prefix not a dir": {`{"id":"keep","prefix":"db","retention_seconds":60,"action":"delete","keep_newest":1}`, ""},
		"overlap":          {`{"id":"other","prefix":"db/sub/","retention_seconds":60,"action":"delete","keep_newest":1}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := sendPolicies(t, handler, http.MethodPost, tc.body)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("add: status %d, body %s, want 400 with %q", w.Code, w.Body, tc.want)
			}
			if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
				t.Errorf("policies = %+v, %v, want the one that keeps 3", held, err)
			}
		})
	}
}
