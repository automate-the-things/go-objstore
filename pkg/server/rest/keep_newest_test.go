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

package rest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// keepNewestBody is an add-policy request, without the closing brace, for a
// five-day policy on the sets under db/.
const keepNewestBody = `{"id":"keep","prefix":"db/","retention_seconds":432000,"action":"delete"`

// newKeepNewestRouter is the REST API on a local store in dir.
func newKeepNewestRouter(t *testing.T, dir string) (*gin.Engine, common.Storage) {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	router, _ := setupTestRouter(t, store)
	return router, store
}

func sendJSON(t *testing.T, router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
	return w
}

// listOnePolicy returns the JSON of the only policy the server lists.
func listOnePolicy(t *testing.T, router *gin.Engine) string {
	t.Helper()
	w := sendJSON(t, router, http.MethodGet, "/api/v1/policies", "")
	var listed struct {
		Policies []json.RawMessage `json:"policies"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || w.Code != http.StatusOK || len(listed.Policies) != 1 {
		t.Fatalf("list: status %d, %v, body %s, want one policy", w.Code, err, w.Body)
	}
	return string(listed.Policies[0])
}

// TestAddPolicy_KeepNewestRoundTrip: the count reaches the store and the
// listing, and a listed policy that is added again keeps it.
func TestAddPolicy_KeepNewestRoundTrip(t *testing.T) {
	router, store := newKeepNewestRouter(t, t.TempDir())
	body := keepNewestBody + `,"keep_newest":3}`
	for range 2 {
		if w := sendJSON(t, router, http.MethodPost, "/api/v1/policies", body); w.Code != http.StatusCreated {
			t.Fatalf("add: status %d, body %s", w.Code, w.Body)
		}
		if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
			t.Fatalf("policies = %+v, %v, want one that keeps 3", held, err)
		}
		if body = listOnePolicy(t, router); !strings.Contains(body, `"keep_newest":3`) {
			t.Fatalf("listed policy = %s, want keep_newest 3", body)
		}
	}
}

// TestAddPolicy_RefusesBadKeepNewest: a refused policy leaves the held one as
// it is.
func TestAddPolicy_RefusesBadKeepNewest(t *testing.T) {
	router, store := newKeepNewestRouter(t, t.TempDir())
	if w := sendJSON(t, router, http.MethodPost, "/api/v1/policies", keepNewestBody+`,"keep_newest":3}`); w.Code != http.StatusCreated {
		t.Fatalf("add: status %d, body %s", w.Code, w.Body)
	}
	const reason = "keep_newest must be a whole number"
	for name, tc := range map[string]struct{ body, want string }{
		"negative":           {keepNewestBody + `,"keep_newest":-1}`, reason},
		"fraction":           {keepNewestBody + `,"keep_newest":1.5}`, reason},
		"above the range":    {keepNewestBody + `,"keep_newest":2147483648}`, reason},
		"string":             {keepNewestBody + `,"keep_newest":"1"}`, reason},
		"null":               {keepNewestBody + `,"keep_newest":null}`, reason},
		"null, other case":   {keepNewestBody + `,"Keep_Newest":null}`, reason},
		"null after a value": {keepNewestBody + `,"keep_newest":1,"keep_newest":null}`, reason},
		"prefix not a dir":   {`{"id":"keep","prefix":"db","retention_seconds":60,"action":"delete","keep_newest":1}`, ""},
		"overlap":            {`{"id":"other","prefix":"db/sub/","retention_seconds":60,"action":"delete","keep_newest":1}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := sendJSON(t, router, http.MethodPost, "/api/v1/policies", tc.body)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("add: status %d, body %s, want 400 with %q", w.Code, w.Body, tc.want)
			}
			if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
				t.Errorf("policies = %+v, %v, want the one that keeps 3", held, err)
			}
		})
	}
}

// TestGetPolicies_OmitsKeepNewestWhenZero: a policy without the setting is
// listed without the field.
func TestGetPolicies_OmitsKeepNewestWhenZero(t *testing.T) {
	router, _ := newKeepNewestRouter(t, t.TempDir())
	for entry, want := range map[string]bool{``: false, `,"keep_newest":0`: false, `,"keep_newest":1`: true} {
		if w := sendJSON(t, router, http.MethodPost, "/api/v1/policies", keepNewestBody+entry+"}"); w.Code != http.StatusCreated {
			t.Fatalf("add with %q: status %d, body %s", entry, w.Code, w.Body)
		}
		if listed := listOnePolicy(t, router); strings.Contains(listed, "keep_newest") != want {
			t.Errorf("policy added with %q is listed as %s, want keep_newest in it: %v", entry, listed, want)
		}
	}
}
