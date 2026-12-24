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
	"errors"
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

// keepKeyAuthorizer allows every action except the overwrite of one key.
type keepKeyAuthorizer struct{ key string }

func (a keepKeyAuthorizer) Authorize(_ context.Context, _ *adapters.Principal, action, resource string) error {
	if action == adapters.ActionOverwrite && resource == a.key {
		return errors.New("overwrite refused")
	}
	return nil
}

// TestQUICPut_KeySpelling: a caller that may not overwrite a key cannot replace
// its object under another spelling of the key. The handler
// cleans the path before it authorizes and stores, so each one is the taken key
// and gets 409. Any other refusal is good too: the stored bytes must stay.
func TestQUICPut_KeySpelling(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	send := newQUICPut(t, "", keepKeyAuthorizer{key: "a/b"})
	put := func(key, body string) string { return send(key, strings.NewReader(body)) }
	if got := put("a/b", "original"); got != servertest.Stored {
		t.Fatalf("put new key = %q, want %q", got, servertest.Stored)
	}
	for _, key := range []string{"a/b", "./a/b", "a/./b", "a//b", "a/b/"} {
		if got := put(key, "replaced"); got == servertest.Stored {
			t.Errorf("put %q was stored, want a refusal (409)", key)
		}
		conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	}
	if got := put("a/c", "free"); got != servertest.Stored {
		t.Errorf("put free key = %q, want %q", got, servertest.Stored)
	}
	conditionaltest.RequireObject(t, store, "a/c", "free", servertest.ContentType)
}

// TestKeyWithColon_NoBackendName: a server without a backend name takes plain
// keys only, for every operation.
func TestKeyWithColon_NoBackendName(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	put := newQUICPut(t, "", keepKeyAuthorizer{key: "a/b"})
	if got := put("a/b", strings.NewReader("original")); got != servertest.Stored {
		t.Fatalf("put new key = %q, want %q", got, servertest.Stored)
	}
	for _, key := range []string{"main:a/b", "other:a/b", ":a/b"} {
		if got := put(key, strings.NewReader("replaced")); got != "400" {
			t.Errorf("put %q = %q, want 400", key, got)
		}
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)

	send := newQUICSend(t)
	for _, tt := range []struct{ name, method, path, body string }{
		{"get", http.MethodGet, "/objects/main:a/b", ""},
		{"head", http.MethodHead, "/objects/main:a/b", ""},
		{"exists", http.MethodHead, "/exists/main:a/b", ""},
		{"exists query", http.MethodGet, "/objects/main:a/b?exists=1", ""},
		{"delete", http.MethodDelete, "/objects/main:a/b", ""},
		{"get metadata", http.MethodGet, "/metadata/main:a/b", ""},
		{"update metadata", http.MethodPatch, "/objects/main:a/b", `{"content_type":"text/other"}`},
		{"list", http.MethodGet, "/objects?prefix=main:a", ""},
		{"archive", http.MethodPost, "/archive", `{"key":"main:a/b","destination_type":"local"}`},
	} {
		if got := send(tt.method, tt.path, tt.body); got != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", tt.name, got)
		}
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	for _, path := range []string{"/objects/a/b", "/objects?prefix=a"} {
		if got := send(http.MethodGet, path, ""); got != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, got)
		}
	}
}

// TestKeyWithColon_BackendName: a server with a backend name keeps every key in
// that backend. The text before a colon selects nothing, and the facade allows no
// colon in the key itself.
func TestKeyWithColon_BackendName(t *testing.T) {
	store, other := servertest.NewLocal(t, t.TempDir()), servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": other, "named": store})
	put := newQUICPut(t, "named", adapters.NewNoOpAuthorizer())
	if got := put("a/b", strings.NewReader("original")); got != servertest.Stored {
		t.Fatalf("put plain key = %q, want %q", got, servertest.Stored)
	}
	for _, key := range []string{"named:a/b", "main:a/b"} {
		if got := put(key, strings.NewReader("replaced")); got != "400" {
			t.Errorf("put %q = %q, want %q", key, got, "400")
		}
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	conditionaltest.RequireAbsent(t, other, "a/b")
}

// listedStorage lists one old object under a fixed key.
type listedStorage struct {
	common.Storage
	key string
}

func (s listedStorage) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return &common.ListResult{Objects: []*common.ObjectInfo{
		{Key: s.key, Metadata: &common.Metadata{LastModified: time.Unix(0, 0)}},
	}}, nil
}

func (listedStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{{ID: "p", Retention: time.Hour, Action: "delete"}}, nil
}

// TestApplyPolicies_KeyWithColon: a policy acts on listed plain keys only.
func TestApplyPolicies_KeyWithColon(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	if err := store.PutWithMetadata(context.Background(), "a/b", strings.NewReader("original"),
		&common.Metadata{ContentType: servertest.ContentType}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	apply := func(key string) {
		t.Helper()
		servertest.InitFacade(t, map[string]common.Storage{"main": listedStorage{store, key}})
		if got := newQUICSend(t)(http.MethodPost, "/policies/apply", ""); got != http.StatusOK {
			t.Fatalf("apply = %d, want 200", got)
		}
	}
	apply("main:a/b")
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	apply("a/b")
	conditionaltest.RequireAbsent(t, store, "a/b")
}

// newQUICSend returns a call that sends one request to a server without a
// backend name or an authorizer and returns the status code.
func newQUICSend(t *testing.T) func(method, path, body string) int {
	t.Helper()
	handler, err := NewHandler("", 1024*1024, 30*time.Second, 30*time.Second, adapters.NewNoOpLogger(), readerAuthenticator{}, nil, nil)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return func(method, path, body string) int {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code
	}
}
