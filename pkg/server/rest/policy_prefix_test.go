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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestAddPolicy_RefusesNullPrefix: a null prefix is refused, since it would be
// read as "", which covers every object. A missing prefix and an empty one
// still add a policy for every object.
func TestAddPolicy_RefusesNullPrefix(t *testing.T) {
	const rest = `"retention_seconds":60,"action":"delete"}`
	for _, tc := range []struct {
		name, body string
		status     int
		prefix     string
	}{
		{"null", `{"id":"p","prefix":null,` + rest, http.StatusBadRequest, ""},
		{"null under another case", `{"id":"p","Prefix":null,` + rest, http.StatusBadRequest, ""},
		{"null after a value", `{"id":"p","prefix":"logs/","prefix":null,` + rest, http.StatusBadRequest, ""},
		{"number", `{"id":"p","prefix":7,` + rest, http.StatusBadRequest, ""},
		{"missing", `{"id":"p",` + rest, http.StatusCreated, ""},
		{"empty", `{"id":"p","prefix":"",` + rest, http.StatusCreated, ""},
		{"set", `{"id":"p","prefix":"logs/",` + rest, http.StatusCreated, "logs/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := memory.New()
			handler := gin.New()
			handler.POST("/policies", newTestHandler(t, storage).AddPolicy)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/policies", strings.NewReader(tc.body)))
			if w.Code != tc.status {
				t.Fatalf("status %d, body %s, want %d", w.Code, w.Body, tc.status)
			}
			if strings.HasPrefix(tc.name, "null") && !strings.Contains(w.Body.String(), "prefix must be a string") {
				t.Errorf("body %s, want it to name the prefix", w.Body)
			}
			got, err := storage.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if tc.status != http.StatusCreated {
				if len(got) != 0 {
					t.Errorf("policies = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0].Prefix != tc.prefix {
				t.Errorf("policies = %+v, want one with prefix %q", got, tc.prefix)
			}
		})
	}
}
