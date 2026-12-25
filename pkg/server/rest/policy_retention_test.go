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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

func TestAddPolicy_RefusesBadRetention(t *testing.T) {
	storage := memory.New()
	router := gin.New()
	router.POST("/policies", newTestHandler(t, storage).AddPolicy)
	for _, action := range []string{"delete", "archive"} {
		for _, seconds := range []int64{0, -1, 9223372037} {
			body := fmt.Sprintf(`{"id":"p","prefix":"a/","retention_seconds":%d,"action":%q,"destination_type":"local"}`, seconds, action)
			req := httptest.NewRequest(http.MethodPost, "/policies", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "retention") {
				t.Errorf("%s with %d seconds: status %d, body %s, want 400 naming the retention", action, seconds, w.Code, w.Body)
			}
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}
