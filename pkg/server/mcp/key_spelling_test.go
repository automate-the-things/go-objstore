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

// TestMCPPut_KeySpelling: a caller that may not overwrite a key cannot replace
// its object under another spelling of the key.
func TestMCPPut_KeySpelling(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	put := newMCPPut(t, "", keepKeyAuthorizer{key: "a/b"})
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

// newMCPSend returns a call that sends one JSON-RPC request to the HTTP handler
// of a server that serves the named backend (empty = the facade's default). It
// returns "ok" or the error code.
func newMCPSend(t *testing.T, backend string, authz adapters.Authorizer) func(body string) string {
	t.Helper()
	srv, err := NewServer(&ServerConfig{
		Mode:          ModeHTTP,
		Backend:       backend,
		Authenticator: rolesAuth{roles: []string{servertest.Role}},
		Authorizer:    authz,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	handler := NewHTTPHandler(srv)
	return func(body string) string {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		var resp struct {
			Error *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("answer %d %q: %v", w.Code, w.Body, err)
		}
		if resp.Error == nil {
			return "ok"
		}
		return strconv.Itoa(resp.Error.Code)
	}
}

// newMCPPut returns the put of a server, see newMCPSend.
func newMCPPut(t *testing.T, backend string, authz adapters.Authorizer) func(key, body string) string {
	t.Helper()
	send := newMCPSend(t, backend, authz)
	return func(key, body string) string {
		if got := send(mcpPutCall(key, body)); got != "ok" {
			return got
		}
		return servertest.Stored
	}
}

// TestKeyWithColon_NoBackendName: a server without a backend name takes plain
// keys only, for every operation.
func TestKeyWithColon_NoBackendName(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	invalid := strconv.Itoa(int(ErrCodeInvalidParams))
	put := newMCPPut(t, "", keepKeyAuthorizer{key: "a/b"})
	if got := put("a/b", "original"); got != servertest.Stored {
		t.Fatalf("put new key = %q, want %q", got, servertest.Stored)
	}
	for _, key := range []string{"main:a/b", "other:a/b", ":a/b"} {
		if got := put(key, "replaced"); got != invalid {
			t.Errorf("put %q = %q, want %q", key, got, invalid)
		}
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)

	send := newMCPSend(t, "", nil)
	call := func(tool, args string) string {
		return send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`)
	}
	read := func(uri string) string {
		return send(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"` + uri + `"}}`)
	}
	for _, tt := range []struct{ tool, args string }{
		{"objstore_get", `{"key":"main:a/b"}`},
		{"objstore_delete", `{"key":"main:a/b"}`},
		{"objstore_exists", `{"key":"main:a/b"}`},
		{"objstore_get_metadata", `{"key":"main:a/b"}`},
		{"objstore_update_metadata", `{"key":"main:a/b","metadata":{"content_type":"text/other"}}`},
		{"objstore_list", `{"prefix":"main:a"}`},
		{"objstore_archive", `{"key":"main:a/b","destination_type":"local"}`},
	} {
		if got := call(tt.tool, tt.args); got != invalid {
			t.Errorf("%s = %q, want %q", tt.tool, got, invalid)
		}
	}
	if got := read("objstore://main:a/b"); got != invalid {
		t.Errorf("read resource = %q, want %q", got, invalid)
	}
	if _, err := NewResourceManager("", "main:a").ListResources(context.Background(), ""); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("list resources = %v, want %v", err, common.ErrInvalidArgument)
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	for name, got := range map[string]string{
		"get":           call("objstore_get", `{"key":"a/b"}`),
		"list":          call("objstore_list", `{"prefix":"a"}`),
		"read resource": read("objstore://a/b"),
	} {
		if got != "ok" {
			t.Errorf("%s of a plain key = %q, want ok", name, got)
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
	put := newMCPPut(t, "named", nil)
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
		if _, err := NewToolExecutor("").Execute(context.Background(), "objstore_apply_policies", nil); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}
	apply("main:a/b")
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	apply("a/b")
	conditionaltest.RequireAbsent(t, store, "a/b")
}

// TestListResources_BackendName: a server with a backend name lists the objects
// of that backend, and each listed resource can be read.
func TestListResources_BackendName(t *testing.T) {
	store, other := servertest.NewLocal(t, t.TempDir()), servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": other, "named": store})
	ctx := context.Background()
	for key, backend := range map[string]common.Storage{"a/b": store, "a/c": other} {
		if err := backend.PutWithMetadata(ctx, key, strings.NewReader("original"), &common.Metadata{ContentType: servertest.ContentType}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	manager := NewResourceManager("named", "")
	resources, err := manager.ListResources(ctx, "")
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	if len(resources) != 1 || resources[0].URI != "objstore://a/b" {
		t.Fatalf("ListResources = %+v, want only a/b", resources)
	}
	if body, _, err := manager.ReadResource(ctx, resources[0].URI); err != nil || body != "original" {
		t.Errorf("ReadResource = %q, %v, want %q", body, err, "original")
	}
}
