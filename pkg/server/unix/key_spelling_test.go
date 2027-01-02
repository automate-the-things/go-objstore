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
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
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

// TestUnixPut_KeySpelling: a caller that may not overwrite a key cannot replace
// its object under another spelling of the key.
func TestUnixPut_KeySpelling(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	put := newUnixPut("", keepKeyAuthorizer{key: "a/b"})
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

// newUnixPut returns the put of a handler that serves the named backend (empty =
// the facade's default).
func newUnixPut(backend string, authz adapters.Authorizer) func(key, body string) string {
	handler := NewHandler(backend, &mockLogger{}, readerAuthenticator{}, authz)
	return func(key, body string) string {
		resp := handler.Handle(context.Background(), unixPutRequest(key, body))
		if resp.Error == nil {
			return servertest.Stored
		}
		return strconv.Itoa(int(resp.Error.Code))
	}
}

// TestKeyWithColon_NoBackendName: a server without a backend name takes plain
// keys only, for every operation.
func TestKeyWithColon_NoBackendName(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	invalid := strconv.Itoa(int(ErrCodeInvalidParams))
	put := newUnixPut("", keepKeyAuthorizer{key: "a/b"})
	if got := put("a/b", "original"); got != servertest.Stored {
		t.Fatalf("put new key = %q, want %q", got, servertest.Stored)
	}
	for _, key := range []string{"main:a/b", "other:a/b", ":a/b"} {
		if got := put(key, "replaced"); got != invalid {
			t.Errorf("put %q = %q, want %q", key, got, invalid)
		}
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)

	handler := NewHandler("", &mockLogger{}, readerAuthenticator{}, nil)
	send := func(method, params string) string {
		resp := handler.Handle(context.Background(), &Request{
			JSONRPC: jsonRPCVersion, Method: method, Params: json.RawMessage(params), ID: 1,
		})
		if resp.Error == nil {
			return "ok"
		}
		return strconv.Itoa(int(resp.Error.Code))
	}
	for _, tt := range []struct{ method, params string }{
		{MethodGet, `{"key":"main:a/b"}`},
		{MethodDelete, `{"key":"main:a/b"}`},
		{MethodExists, `{"key":"main:a/b"}`},
		{MethodGetMetadata, `{"key":"main:a/b"}`},
		{MethodUpdateMetadata, `{"key":"main:a/b","metadata":{"content_type":"text/other"}}`},
		{MethodList, `{"prefix":"main:a"}`},
		{MethodArchive, `{"key":"main:a/b","destination_type":"local"}`},
	} {
		if got := send(tt.method, tt.params); got != invalid {
			t.Errorf("%s = %q, want %q", tt.method, got, invalid)
		}
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	for method, params := range map[string]string{MethodGet: `{"key":"a/b"}`, MethodList: `{"prefix":"a"}`} {
		if got := send(method, params); got != "ok" {
			t.Errorf("%s of a plain key = %q, want ok", method, got)
		}
	}
}

// TestKeyWithColon_BackendName: a server with a backend name keeps every key in
// that backend. The text before a colon selects nothing, and the facade allows no
// colon in the key itself.
func TestKeyWithColon_BackendName(t *testing.T) {
	store, other := servertest.NewLocal(t, t.TempDir()), servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": other, "named": store})
	invalid := strconv.Itoa(int(ErrCodeInvalidParams))
	put := newUnixPut("named", adapters.NewNoOpAuthorizer())
	if got := put("a/b", "original"); got != servertest.Stored {
		t.Fatalf("put plain key = %q, want %q", got, servertest.Stored)
	}
	for _, key := range []string{"named:a/b", "main:a/b"} {
		if got := put(key, "replaced"); got != invalid {
			t.Errorf("put %q = %q, want %q", key, got, invalid)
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
		handler := NewHandler("", &mockLogger{}, readerAuthenticator{}, nil)
		resp := handler.Handle(context.Background(), &Request{JSONRPC: jsonRPCVersion, Method: MethodApplyPolicies, ID: 1})
		if resp.Error != nil {
			t.Fatalf("apply = %+v, want no error", resp.Error)
		}
	}
	apply("main:a/b")
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	apply("a/b")
	conditionaltest.RequireAbsent(t, store, "a/b")
}
