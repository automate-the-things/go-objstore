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
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"google.golang.org/grpc/metadata"
)

// readerAuthenticator authenticates every request as a principal holding only
// the "reader" role.
type readerAuthenticator struct{}

func (readerAuthenticator) AuthenticateHTTP(_ context.Context, _ *http.Request) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

func (readerAuthenticator) AuthenticateGRPC(_ context.Context, _ metadata.MD) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

func (readerAuthenticator) AuthenticateMTLS(_ context.Context, _ *tls.ConnectionState) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

func newAuthzHandler(t *testing.T, auth adapters.Authenticator, authz adapters.Authorizer) *Handler {
	t.Helper()
	storage := newMockLifecycleStorage()
	initTestFacade(t, storage)
	handler, err := NewHandler("", 100*1024*1024, 30*time.Second, 30*time.Second, adapters.NewNoOpLogger(), auth, authz, nil)
	if err != nil {
		t.Fatalf("NewHandler failed: %v", err)
	}
	return handler
}

// TestQUICAuthorizationBackwardCompat verifies the default (NoOp) authorizer
// allows all operations.
func TestQUICAuthorizationBackwardCompat(t *testing.T) {
	handler := newAuthzHandler(t, adapters.NewNoOpAuthenticator(), adapters.NewNoOpAuthorizer())

	req := httptest.NewRequest(http.MethodPut, "/objects/k1", strings.NewReader("data"))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Errorf("default authorizer PUT = %d, want %d (body=%s)", w.Code, http.StatusCreated, w.Body.String())
	}
}

// TestQUICAuthorizationEnforced verifies a restrictive RBAC authorizer allows
// read but forbids write/delete/admin with HTTP 403.
func TestQUICAuthorizationEnforced(t *testing.T) {
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"reader": {adapters.ActionRead, adapters.ActionList},
	})
	handler := newAuthzHandler(t, readerAuthenticator{}, authz)

	t.Run("denied write", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/objects/k1", strings.NewReader("data"))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("PUT = %d, want 403", w.Code)
		}
	})

	t.Run("denied delete", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, "/objects/k1", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("DELETE = %d, want 403", w.Code)
		}
	})

	t.Run("denied admin policies", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/policies", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("GET /policies = %d, want 403", w.Code)
		}
	})

	t.Run("allowed read not forbidden", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/objects/k1", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("GET should be allowed for reader, got 403")
		}
	})

	t.Run("health public", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("health must remain public, got 403")
		}
	})
}

// TestQUICPut_WriteOnly: only a caller with write and overwrite can
// replace an object.
func TestQUICPut_WriteOnly(t *testing.T) {
	want := servertest.Answers{Taken: "409", Unsupported: "501", Forbidden: "403"}
	servertest.Run(t, want, func(t *testing.T, _ common.Storage, authz adapters.Authorizer) servertest.Put {
		put := newQUICPut(t, "", authz)
		return func(key, body string) string { return put(key, strings.NewReader(body)) }
	})
}

// newQUICPut returns the put of a handler that serves the named backend (empty =
// the facade's default) to a caller with servertest.Role.
func newQUICPut(t *testing.T, backend string, authz adapters.Authorizer) func(key string, body io.Reader) string {
	t.Helper()
	handler, err := NewHandler(backend, 1024*1024, 30*time.Second, 30*time.Second, adapters.NewNoOpLogger(), readerAuthenticator{}, authz, nil)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return func(key string, body io.Reader) string {
		req := httptest.NewRequest(http.MethodPut, "/objects/"+key, body)
		req.Header.Set("Content-Type", servertest.ContentType)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code == http.StatusCreated {
			return servertest.Stored
		}
		return strconv.Itoa(w.Code)
	}
}

// TestQUICPut_WriteOnly_UnsupportedBackendLeavesBodyUnread: the refusal does
// not wait for the upload.
func TestQUICPut_WriteOnly_UnsupportedBackendLeavesBodyUnread(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": servertest.Plain(store)})
	put := newQUICPut(t, "", servertest.Authorizer(adapters.ActionWrite))
	if got := put("key", conditionaltest.UnreadReader(t)); got != "501" {
		t.Errorf("answer = %q, want 501", got)
	}
	conditionaltest.RequireAbsent(t, store, "key")
}

// seededStore returns the facade's default backend with an object at "old".
func seededStore(t *testing.T) common.Storage {
	t.Helper()
	store := servertest.NewLocal(t, t.TempDir())
	if err := store.PutWithMetadata(context.Background(), "old", strings.NewReader("original"),
		&common.Metadata{ContentType: "text/original"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	return store
}

// newMetadataUpdate returns a function that updates the metadata of a key through
// a handler with authz, and gives back the status and the body of a refusal.
func newMetadataUpdate(t *testing.T, authz adapters.Authorizer) func(key string) string {
	t.Helper()
	handler, err := NewHandler("", 1024*1024, 30*time.Second, 30*time.Second, adapters.NewNoOpLogger(), readerAuthenticator{}, authz, nil)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return func(key string) string {
		body := strings.NewReader(`{"content_type":"` + servertest.ContentType + `"}`)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/objects/"+key, body))
		if w.Code == http.StatusOK {
			return servertest.Stored
		}
		return strconv.Itoa(w.Code) + " " + strings.TrimSpace(w.Body.String())
	}
}

// updateForbidden is the answer of the gate to a refused request.
const updateForbidden = "403 forbidden"

// TestUpdateMetadata_WriteOnlyRefused: a caller without overwrite cannot change
// the metadata of an object, and the answer does not tell whether the key has one.
func TestUpdateMetadata_WriteOnlyRefused(t *testing.T) {
	store := seededStore(t)
	update := newMetadataUpdate(t, servertest.Authorizer(adapters.ActionWrite))
	for _, key := range []string{"old", "absent"} {
		if got := update(key); got != updateForbidden {
			t.Errorf("update of %q = %q, want %q", key, got, updateForbidden)
		}
	}
	conditionaltest.RequireObject(t, store, "old", "original", "text/original")
	conditionaltest.RequireAbsent(t, store, "absent")
}

// TestUpdateMetadata_WithOverwrite: write and overwrite together change the
// metadata, overwrite alone does not.
func TestUpdateMetadata_WithOverwrite(t *testing.T) {
	for _, tt := range []struct {
		name                string
		actions             []string
		answer, contentType string
	}{
		{"write and overwrite", []string{adapters.ActionWrite, adapters.ActionOverwrite}, servertest.Stored, servertest.ContentType},
		{"overwrite alone", []string{adapters.ActionOverwrite}, updateForbidden, "text/original"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := seededStore(t)
			update := newMetadataUpdate(t, servertest.Authorizer(tt.actions...))
			if got := update("old"); got != tt.answer {
				t.Errorf("update = %q, want %q", got, tt.answer)
			}
			conditionaltest.RequireObject(t, store, "old", "original", tt.contentType)
		})
	}
}
