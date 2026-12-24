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

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
)

// keepKeyAuthorizer allows every action except the overwrite of one key.
type keepKeyAuthorizer struct{ key string }

func (a keepKeyAuthorizer) Authorize(_ context.Context, _ *adapters.Principal, action, resource string) error {
	if action == adapters.ActionOverwrite && resource == a.key {
		return errors.New("overwrite refused")
	}
	return nil
}

// TestMCPPut_KeySpelling: a caller that may not overwrite a key cannot replace
// its object under another spelling of the key.
func TestMCPPut_KeySpelling(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	server := createTestServer(t, store, ModeHTTP)
	server.config.Authenticator = rolesAuth{roles: []string{servertest.Role}}
	server.config.Authorizer = keepKeyAuthorizer{key: "a/b"}
	handler := NewHTTPHandler(server)
	put := func(key, body string) string {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(mcpPutCall(key, body))))
		var resp struct {
			Error *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("answer %d %q: %v", w.Code, w.Body, err)
		}
		if resp.Error == nil {
			return servertest.Stored
		}
		return strconv.Itoa(resp.Error.Code)
	}
	taken := strconv.Itoa(int(jsonrpc.CodeAlreadyExists))
	invalid := strconv.Itoa(int(ErrCodeInvalidParams))
	if got := put("a/b", "original"); got != servertest.Stored {
		t.Fatalf("put new key = %q, want %q", got, servertest.Stored)
	}
	for _, tt := range []struct{ key, want string }{
		{"a/b", taken},
		{"./a/b", invalid},
		{"a/./b", invalid},
		{"a//b", invalid},
		{"a/b/", invalid},
	} {
		if got := put(tt.key, "replaced"); got != tt.want {
			t.Errorf("put %q = %q, want %q", tt.key, got, tt.want)
		}
		conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	}
	if got := put("a/c", "free"); got != servertest.Stored {
		t.Errorf("put free key = %q, want %q", got, servertest.Stored)
	}
	conditionaltest.RequireObject(t, store, "a/c", "free", servertest.ContentType)
}
