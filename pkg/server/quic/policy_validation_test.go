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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandleAddPolicy_RefusesInvalidPolicy(t *testing.T) {
	handler, storage := setupTestHandler(t) // a local store
	for name, policy := range map[string]string{
		"empty ID":       `"id":"","action":"delete"`,
		"unknown action": `"id":"p","action":"compress"`,
	} {
		body := fmt.Sprintf(`{"prefix":"a/","retention_seconds":3600,%s}`, policy)
		req := httptest.NewRequest(http.MethodPost, "/policies", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, body %s, want 400", name, w.Code, w.Body)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}
