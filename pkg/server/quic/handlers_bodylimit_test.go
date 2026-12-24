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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestHandlePut_UnknownLengthLimit: a PUT without a Content-Length passes the
// length check up front. A body past the limit is refused while it is read and
// stores nothing; a body of exactly the limit is stored whole.
func TestHandlePut_UnknownLengthLimit(t *testing.T) {
	const maxBody = 64
	for _, authz := range []struct {
		name    string
		actions []string
	}{
		{"plain put", []string{adapters.ActionWrite, adapters.ActionOverwrite}},
		{"create", []string{adapters.ActionWrite}},
	} {
		for _, tt := range []struct {
			name string
			size int
			code int
		}{
			{"at the limit", maxBody, http.StatusCreated},
			{"one byte over", maxBody + 1, http.StatusRequestEntityTooLarge},
			{"far over", 10 * maxBody, http.StatusRequestEntityTooLarge},
		} {
			t.Run(authz.name+"/"+tt.name, func(t *testing.T) {
				store := servertest.NewLocal(t, t.TempDir())
				servertest.InitFacade(t, map[string]common.Storage{"main": store})
				handler, err := NewHandler("", maxBody, 30*time.Second, 30*time.Second, adapters.NewNoOpLogger(),
					readerAuthenticator{}, servertest.Authorizer(authz.actions...), nil)
				if err != nil {
					t.Fatalf("NewHandler: %v", err)
				}
				body := strings.Repeat("A", tt.size)
				req := httptest.NewRequest(http.MethodPut, "/objects/key", strings.NewReader(body))
				req.Header.Set("Content-Type", servertest.ContentType)
				req.ContentLength = -1
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != tt.code {
					t.Errorf("PUT of %d bytes = %d, want %d", tt.size, w.Code, tt.code)
				}
				if tt.code == http.StatusCreated {
					conditionaltest.RequireObject(t, store, "key", body, servertest.ContentType)
				} else {
					conditionaltest.RequireAbsent(t, store, "key")
				}
			})
		}
	}
}
