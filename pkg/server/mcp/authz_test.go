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
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
	"github.com/jeremyhahn/go-objstore/pkg/server/middleware"
	"github.com/sourcegraph/jsonrpc2"
	"google.golang.org/grpc/metadata"
)

// readerOnlyAuth authenticates every request as a principal with only the
// "reader" role.
type readerOnlyAuth struct{}

func (readerOnlyAuth) AuthenticateHTTP(_ context.Context, _ *http.Request) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

func (readerOnlyAuth) AuthenticateGRPC(_ context.Context, _ metadata.MD) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

func (readerOnlyAuth) AuthenticateMTLS(_ context.Context, _ *tls.ConnectionState) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

// newMCPHandlerWithAuthz builds the HTTP handler, mounted directly, for the
// given auth/authz.
func newMCPHandlerWithAuthz(t *testing.T, auth adapters.Authenticator, authz adapters.Authorizer) http.Handler {
	t.Helper()
	storage := NewMockStorage()
	server := createTestServer(t, storage, ModeHTTP)
	server.config.Authenticator = auth
	server.config.Authorizer = authz
	return NewHTTPHandler(server)
}

func mcpToolCall(tool string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":{"key":"k1","data":"hello","prefix":""}}}`
}

// TestMCPAuthorizationBackwardCompat verifies the default (NoOp) authorizer
// allows tool calls.
func TestMCPAuthorizationBackwardCompat(t *testing.T) {
	handler := newMCPHandlerWithAuthz(t, adapters.NewNoOpAuthenticator(), adapters.NewNoOpAuthorizer())

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(mcpToolCall("objstore_put")))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code == http.StatusForbidden {
		t.Errorf("default authorizer forbade objstore_put, got 403")
	}
}

// TestMCPAuthorizationEnforced verifies a restrictive RBAC authorizer permits
// read-ish tools and forbids mutating/admin tools with HTTP 403.
func TestMCPAuthorizationEnforced(t *testing.T) {
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"reader": {adapters.ActionRead, adapters.ActionList},
	})
	handler := newMCPHandlerWithAuthz(t, readerOnlyAuth{}, authz)

	do := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}

	t.Run("allowed read tool", func(t *testing.T) {
		if code := do(mcpToolCall("objstore_get")); code == http.StatusForbidden {
			t.Errorf("objstore_get should be allowed for reader, got 403")
		}
	})

	t.Run("allowed list tool", func(t *testing.T) {
		if code := do(mcpToolCall("objstore_list")); code == http.StatusForbidden {
			t.Errorf("objstore_list should be allowed for reader, got 403")
		}
	})

	t.Run("denied write tool", func(t *testing.T) {
		if code := do(mcpToolCall("objstore_put")); code != http.StatusForbidden {
			t.Errorf("objstore_put should be forbidden for reader, got %d", code)
		}
	})

	t.Run("denied delete tool", func(t *testing.T) {
		if code := do(mcpToolCall("objstore_delete")); code != http.StatusForbidden {
			t.Errorf("objstore_delete should be forbidden for reader, got %d", code)
		}
	})

	t.Run("denied admin tool", func(t *testing.T) {
		if code := do(mcpToolCall("objstore_add_policy")); code != http.StatusForbidden {
			t.Errorf("objstore_add_policy should be forbidden for reader, got %d", code)
		}
	})
}

// TestMCPStdioRateLimit verifies stdio requests are rejected with the shared
// rate-limited code once the bucket is exhausted.
func TestMCPStdioRateLimit(t *testing.T) {
	storage := NewMockStorage()
	server := createTestServer(t, storage, ModeStdio)
	server.config.EnableRateLimit = true
	server.config.RateLimitConfig = &middleware.RateLimitConfig{RequestsPerSecond: 1, Burst: 1}
	server.rateLimiter = middleware.NewRateLimiter(server.config.RateLimitConfig, server.config.Logger)
	defer server.rateLimiter.Stop()
	handler := NewRPCHandler(server)

	req := &jsonrpc2.Request{Method: "ping"}

	if _, err := handler.Handle(context.Background(), nil, req); err != nil {
		t.Fatalf("first request should pass: %v", err)
	}

	_, err := handler.Handle(context.Background(), nil, req)
	rpcErr, ok := err.(*jsonrpc2.Error)
	if !ok || rpcErr.Code != jsonrpc.CodeRateLimited {
		t.Errorf("second request should be rate limited with %d, got %v", jsonrpc.CodeRateLimited, err)
	}
}

// TestMCPStdioAuthzDenialUsesForbiddenCode verifies that stdio-mode
// authorization denials surface as the implementation-defined forbidden code
// (-32001), not as a malformed-request error (-32600).
func TestMCPStdioAuthzDenialUsesForbiddenCode(t *testing.T) {
	storage := NewMockStorage()
	server := createTestServer(t, storage, ModeStdio)
	server.config.EnforceStdioAuthz = true
	// Deny everything: RBAC map with no role grants.
	server.config.Authorizer = adapters.NewRBACAuthorizer(map[string][]string{})
	handler := NewRPCHandler(server)

	params := json.RawMessage(`{"name":"objstore_put","arguments":{"key":"k1","data":"hello"}}`)
	req := &jsonrpc2.Request{Method: methodToolsCall, Params: &params}

	_, err := handler.Handle(context.Background(), nil, req)
	if err == nil {
		t.Fatal("expected authorization denial")
	}
	rpcErr, ok := err.(*jsonrpc2.Error)
	if !ok {
		t.Fatalf("expected *jsonrpc2.Error, got %T: %v", err, err)
	}
	if rpcErr.Code != ErrCodeForbidden {
		t.Errorf("authz denial code = %d, want %d (ErrCodeForbidden)", rpcErr.Code, ErrCodeForbidden)
	}
}

// rolesAuth authenticates every HTTP request as a principal holding roles.
type rolesAuth struct{ roles []string }

func (a rolesAuth) AuthenticateHTTP(_ context.Context, _ *http.Request) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "p-1", Roles: a.roles}, nil
}

func (a rolesAuth) AuthenticateGRPC(_ context.Context, _ metadata.MD) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "p-1", Roles: a.roles}, nil
}

func (a rolesAuth) AuthenticateMTLS(_ context.Context, _ *tls.ConnectionState) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "p-1", Roles: a.roles}, nil
}

func mcpPutCall(key, data string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"objstore_put","arguments":{"key":"` +
		key + `","data":"` + base64.StdEncoding.EncodeToString([]byte(data)) + `","metadata":{"content_type":"` + servertest.ContentType + `"}}}}`
}

func mcpStoredBytes(t *testing.T, storage common.Storage, key string) string {
	t.Helper()
	rc, err := storage.GetWithContext(context.Background(), key)
	if err != nil {
		t.Fatalf("get %q: %v", key, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	return string(b)
}

// TestMCPPut_WriteOnly: on a directly mounted HTTP handler, only a caller with write and
// overwrite can replace an object with objstore_put.
func TestMCPPut_WriteOnly(t *testing.T) {
	want := servertest.Answers{
		Taken:       strconv.Itoa(int(jsonrpc.CodeAlreadyExists)),
		Unsupported: strconv.Itoa(int(jsonrpc.CodeUnimplemented)),
		Forbidden:   strconv.Itoa(http.StatusForbidden), // the HTTP gate refuses the call
	}
	servertest.Run(t, want, func(t *testing.T, store common.Storage, authz adapters.Authorizer) servertest.Put {
		server := createTestServer(t, store, ModeHTTP)
		server.config.Authenticator = rolesAuth{roles: []string{servertest.Role}}
		server.config.Authorizer = authz
		handler := NewHTTPHandler(server)
		return func(key, body string) string { return mcpAnswer(handler, mcpPutCall(key, body)) }
	})
}

// mcpAnswer posts call to handler. It returns servertest.Stored, the status of a
// refusal of the HTTP gate, or the code of the JSON-RPC error.
func mcpAnswer(handler http.Handler, call string) string {
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(call)))
	if w.Code != http.StatusOK {
		return strconv.Itoa(w.Code)
	}
	var resp struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		return err.Error()
	}
	if resp.Error == nil {
		return servertest.Stored
	}
	return strconv.Itoa(resp.Error.Code)
}

// TestMCPStdioPutOverwrite: stdio with EnforceStdioAuthz refuses the overwrite
// with jsonrpc.CodeAlreadyExists; without it, stdio skips the check as it skips the gate.
func TestMCPStdioPutOverwrite(t *testing.T) {
	for _, enforce := range []bool{true, false} {
		t.Run(map[bool]string{true: "enforced", false: "not enforced"}[enforce], func(t *testing.T) {
			storage := servertest.NewLocal(t, t.TempDir())
			server := createTestServer(t, storage, ModeStdio)
			server.config.EnforceStdioAuthz = enforce
			// The anonymous stdio principal has no roles, so an RBAC map cannot
			// grant it write; use an authorizer that allows all but overwrite.
			server.config.Authorizer = writeOnlyAuthorizer{}
			handler := NewRPCHandler(server)

			call := func(data string) error {
				params := json.RawMessage(`{"name":"objstore_put","arguments":{"key":"snap","data":"` +
					base64.StdEncoding.EncodeToString([]byte(data)) + `"}}`)
				_, err := handler.Handle(context.Background(), nil, &jsonrpc2.Request{Method: methodToolsCall, Params: &params})
				return err
			}

			if err := call("original"); err != nil {
				t.Fatalf("put new key: %v", err)
			}
			err := call("replaced")
			want := "replaced"
			if enforce {
				want = "original"
				rpcErr, ok := err.(*jsonrpc2.Error)
				if !ok || rpcErr.Code != jsonrpc.CodeAlreadyExists {
					t.Fatalf("put existing key = %v, want already exists", err)
				}
			} else if err != nil {
				t.Fatalf("put existing key without EnforceStdioAuthz: %v", err)
			}
			if got := mcpStoredBytes(t, storage, "snap"); got != want {
				t.Fatalf("stored bytes = %q, want %q", got, want)
			}
		})
	}
}

// writeOnlyAuthorizer allows every action except overwrite.
type writeOnlyAuthorizer struct{}

// countingAuth is a rolesAuth that counts the HTTP requests it authenticates.
type countingAuth struct {
	rolesAuth
	calls atomic.Int32
}

func (a *countingAuth) AuthenticateHTTP(ctx context.Context, r *http.Request) (*adapters.Principal, error) {
	a.calls.Add(1)
	return a.rolesAuth.AuthenticateHTTP(ctx, r)
}

// TestMCPHTTPAuthenticatesOnce: one request is authenticated once, on a directly
// mounted handler and on the one Server.Start mounts. The server also has
// EnforceStdioAuthz, which must not authorize the anonymous principal over HTTP.
func TestMCPHTTPAuthenticatesOnce(t *testing.T) {
	newServer := func(t *testing.T) (*Server, *countingAuth) {
		auth := &countingAuth{rolesAuth: rolesAuth{roles: []string{servertest.Role}}}
		server := createTestServer(t, servertest.NewLocal(t, t.TempDir()), ModeHTTP)
		server.config.Authenticator = auth
		server.config.Authorizer = servertest.Authorizer(adapters.ActionWrite)
		server.config.EnforceStdioAuthz = true
		return server, auth
	}
	put := func(t *testing.T, url string, auth *countingAuth) {
		t.Helper()
		resp, err := http.Post(url, "application/json", strings.NewReader(mcpPutCall("snap", "data")))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read answer: %v", err)
		}
		if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"error"`) {
			t.Fatalf("put = %d %s, want stored", resp.StatusCode, body)
		}
		if n := auth.calls.Load(); n != 1 {
			t.Fatalf("authenticator ran %d times for one request, want 1", n)
		}
	}

	t.Run("mounted directly", func(t *testing.T) {
		server, auth := newServer(t)
		ts := httptest.NewServer(NewHTTPHandler(server))
		defer ts.Close()
		put(t, ts.URL, auth)
	})

	t.Run("mounted by Start", func(t *testing.T) {
		server, auth := newServer(t)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		server.config.HTTPAddress = ln.Addr().String()
		_ = ln.Close()

		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan error, 1)
		go func() { stopped <- server.Start(ctx) }()
		defer func() {
			cancel()
			<-stopped
		}()
		url := "http://" + server.config.HTTPAddress
		for i := 0; ; i++ {
			resp, err := http.Get(url + "/health")
			if err == nil {
				_ = resp.Body.Close()
				break
			}
			if i == 200 {
				t.Fatalf("server did not start: %v", err)
			}
			time.Sleep(5 * time.Millisecond)
		}
		put(t, url, auth)
	})
}

// noPrincipalAuth accepts every HTTP request but returns no principal.
type noPrincipalAuth struct{ rolesAuth }

func (noPrincipalAuth) AuthenticateHTTP(context.Context, *http.Request) (*adapters.Principal, error) {
	return nil, nil
}

// TestMCPMissingPrincipal: a call without a principal is never exempt from
// authorization; only the stdio transport without EnforceStdioAuthz is.
func TestMCPMissingPrincipal(t *testing.T) {
	newServer := func(t *testing.T) (*Server, common.Storage) {
		storage := servertest.NewLocal(t, t.TempDir())
		server := createTestServer(t, storage, ModeHTTP)
		server.config.Authorizer = writeOnlyAuthorizer{}
		if err := storage.PutWithContext(context.Background(), "snap", strings.NewReader("original")); err != nil {
			t.Fatalf("seed: %v", err)
		}
		return server, storage
	}
	requireOriginal := func(t *testing.T, storage common.Storage) {
		t.Helper()
		if got := mcpStoredBytes(t, storage, "snap"); got != "original" {
			t.Fatalf("stored bytes = %q, want the original", got)
		}
	}

	t.Run("authenticator returns none", func(t *testing.T) {
		server, storage := newServer(t)
		server.config.Authenticator = noPrincipalAuth{}
		w := httptest.NewRecorder()
		NewHTTPHandler(server).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(mcpPutCall("snap", "new"))))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("answer = %d, want 401", w.Code)
		}
		requireOriginal(t, storage)
	})

	t.Run("HTTP call past the gate", func(t *testing.T) {
		server, _ := newServer(t)
		_, err := NewHTTPHandler(server).handler.Handle(context.Background(), nil, &jsonrpc2.Request{Method: "ping"})
		var rpcErr *jsonrpc2.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeForbidden {
			t.Fatalf("answer = %v, want forbidden", err)
		}
	})

	t.Run("direct CallTool", func(t *testing.T) {
		server, storage := newServer(t)
		_, err := server.CallTool(context.Background(), "objstore_put", map[string]any{
			"key": "snap", "data": base64.StdEncoding.EncodeToString([]byte("new")),
		})
		if !errors.Is(err, common.ErrAlreadyExists) {
			t.Fatalf("put existing key = %v, want already exists", err)
		}
		requireOriginal(t, storage)
	})

	t.Run("direct CallTool without write", func(t *testing.T) {
		server, storage := newServer(t)
		server.config.Authorizer = servertest.Authorizer() // denies the anonymous principal everything
		for _, key := range []string{"new", "snap"} {
			_, err := server.CallTool(context.Background(), "objstore_put", map[string]any{
				"key": key, "data": base64.StdEncoding.EncodeToString([]byte("new")),
			})
			if !errors.Is(err, common.ErrPermissionDenied) {
				t.Errorf("put %q = %v, want %v", key, err, common.ErrPermissionDenied)
			}
		}
		conditionaltest.RequireAbsent(t, storage, "new")
		requireOriginal(t, storage)
	})
}

// contextKeeper is a storage that keeps the context of the last read.
type contextKeeper struct {
	common.Storage
	ctx context.Context
}

func (k *contextKeeper) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	k.ctx = ctx
	return k.Storage.GetWithContext(ctx, key)
}

// authorizerFunc is an Authorizer made of one function.
type authorizerFunc func(principal *adapters.Principal, action string) error

func (f authorizerFunc) Authorize(_ context.Context, principal *adapters.Principal, action, _ string) error {
	return f(principal, action)
}

// TestMCPDirectCallAsksForWrite: Server.CallTool asks for the write permission
// also when its context comes from a call that passed a gate or was exempt.
func TestMCPDirectCallAsksForWrite(t *testing.T) {
	denyWrite := authorizerFunc(func(_ *adapters.Principal, action string) error {
		if action == adapters.ActionWrite {
			return adapters.ErrInsufficientPermissions
		}
		return nil
	})
	denyAnonymous := authorizerFunc(func(principal *adapters.Principal, _ string) error {
		if principal.ID == anonymousMCPPrincipal().ID {
			return adapters.ErrInsufficientPermissions
		}
		return nil
	})
	tests := []struct {
		name    string
		mode    ServerMode
		enforce bool
		authz   adapters.Authorizer
		want    error
	}{
		{"HTTP, write denied", ModeHTTP, false, denyWrite, common.ErrPermissionDenied},
		{"HTTP, principal may write", ModeHTTP, false, denyAnonymous, nil},
		{"stdio enforced, write denied", ModeStdio, true, denyWrite, common.ErrPermissionDenied},
		{"stdio exempt, write denied", ModeStdio, false, denyWrite, common.ErrPermissionDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := &contextKeeper{Storage: servertest.NewLocal(t, t.TempDir())}
			if err := storage.PutWithContext(context.Background(), "snap", strings.NewReader("original")); err != nil {
				t.Fatalf("seed: %v", err)
			}
			server := createTestServer(t, storage, tt.mode)
			server.config.Authenticator = rolesAuth{roles: []string{servertest.Role}}
			server.config.Authorizer = tt.authz
			server.config.EnforceStdioAuthz = tt.enforce

			if tt.mode == ModeHTTP {
				call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"objstore_get","arguments":{"key":"snap"}}}`
				NewHTTPHandler(server).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(call)))
			} else {
				params := json.RawMessage(`{"name":"objstore_get","arguments":{"key":"snap"}}`)
				if _, err := NewRPCHandler(server).Handle(context.Background(), nil, &jsonrpc2.Request{Method: methodToolsCall, Params: &params}); err != nil {
					t.Fatalf("get: %v", err)
				}
			}
			if storage.ctx == nil {
				t.Fatal("the read did not reach the storage")
			}

			_, err := server.CallTool(context.WithoutCancel(storage.ctx), putTool, map[string]any{
				"key": "new", "data": base64.StdEncoding.EncodeToString([]byte("data")),
			})
			if !errors.Is(err, tt.want) {
				t.Errorf("direct put = %v, want %v", err, tt.want)
			}
			if tt.want != nil {
				conditionaltest.RequireAbsent(t, storage, "new")
			}
		})
	}
}

// countingAuthorizer allows everything and counts the questions.
type countingAuthorizer struct{ calls atomic.Int32 }

func (a *countingAuthorizer) Authorize(context.Context, *adapters.Principal, string, string) error {
	a.calls.Add(1)
	return nil
}

// TestMCPHTTPBodyReadFailure: a body that cannot be read to its end is refused
// before authorization, also when the part before the failure is a whole put.
func TestMCPHTTPBodyReadFailure(t *testing.T) {
	call := mcpPutCall("new", "data")
	tests := []struct {
		name string
		body io.Reader
		want int
	}{
		{"past the limit", strings.NewReader(call + strings.Repeat(" ", 10)), http.StatusRequestEntityTooLarge},
		{"broken", io.MultiReader(strings.NewReader(call), conditionaltest.FailingReader(0)), http.StatusBadRequest},
		{"at the limit", strings.NewReader(call), http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := servertest.NewLocal(t, t.TempDir())
			server := createTestServer(t, storage, ModeHTTP)
			authz := &countingAuthorizer{}
			server.config.Authorizer = authz
			server.config.MaxBodySize = int64(len(call))

			w := httptest.NewRecorder()
			NewHTTPHandler(server).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", tt.body))
			if w.Code != tt.want {
				t.Errorf("answer = %d %q, want %d", w.Code, w.Body, tt.want)
			}
			if tt.want == http.StatusOK {
				if got := mcpStoredBytes(t, storage, "new"); got != "data" {
					t.Errorf("stored bytes = %q, want %q", got, "data")
				}
				return
			}
			if n := authz.calls.Load(); n != 0 {
				t.Errorf("the authorizer was asked %d times, want 0", n)
			}
			conditionaltest.RequireAbsent(t, storage, "new")
		})
	}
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

// mcpUpdateCall is the tools/call request of a metadata update of key.
func mcpUpdateCall(key string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + mcpUpdateParams(key) + `}`
}

func mcpUpdateParams(key string) string {
	return `{"name":"objstore_update_metadata","arguments":{"key":"` + key +
		`","metadata":{"content_type":"` + servertest.ContentType + `"}}}`
}

// newMetadataUpdate returns a function that updates the metadata of a key through
// the HTTP handler of a server with authz.
func newMetadataUpdate(t *testing.T, store common.Storage, authz adapters.Authorizer) func(key string) string {
	t.Helper()
	server := createTestServer(t, store, ModeHTTP)
	server.config.Authenticator = rolesAuth{roles: []string{servertest.Role}}
	server.config.Authorizer = authz
	handler := NewHTTPHandler(server)
	return func(key string) string { return mcpAnswer(handler, mcpUpdateCall(key)) }
}

// updateForbidden is the code of a refused tool call.
var updateForbidden = strconv.Itoa(int(ErrCodeForbidden))

// TestUpdateMetadata_WriteOnlyRefused: a caller without overwrite cannot change
// the metadata of an object, and the answer does not tell whether the key has one.
func TestUpdateMetadata_WriteOnlyRefused(t *testing.T) {
	store := seededStore(t)
	update := newMetadataUpdate(t, store, servertest.Authorizer(adapters.ActionWrite))
	for _, key := range []string{"old", "absent"} {
		if got := update(key); got != updateForbidden {
			t.Errorf("update of %q = %q, want %q", key, got, updateForbidden)
		}
	}
	conditionaltest.RequireObject(t, store, "old", "original", "text/original")
	conditionaltest.RequireAbsent(t, store, "absent")
}

// TestUpdateMetadata_WithOverwrite: write and overwrite together change the
// metadata. Overwrite alone does not pass the HTTP gate, which asks for write.
func TestUpdateMetadata_WithOverwrite(t *testing.T) {
	for _, tt := range []struct {
		name                string
		actions             []string
		answer, contentType string
	}{
		{"write and overwrite", []string{adapters.ActionWrite, adapters.ActionOverwrite}, servertest.Stored, servertest.ContentType},
		{"overwrite alone", []string{adapters.ActionOverwrite}, strconv.Itoa(http.StatusForbidden), "text/original"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := seededStore(t)
			update := newMetadataUpdate(t, store, servertest.Authorizer(tt.actions...))
			if got := update("old"); got != tt.answer {
				t.Errorf("update = %q, want %q", got, tt.answer)
			}
			conditionaltest.RequireObject(t, store, "old", "original", tt.contentType)
		})
	}
}

// TestUpdateMetadata_Stdio: a stdio call is asked for overwrite only if the server
// enforces authorization on stdio.
func TestUpdateMetadata_Stdio(t *testing.T) {
	for _, enforce := range []bool{true, false} {
		t.Run(map[bool]string{true: "enforced", false: "not enforced"}[enforce], func(t *testing.T) {
			store := seededStore(t)
			server := createTestServer(t, store, ModeStdio)
			server.config.EnforceStdioAuthz = enforce
			server.config.Authorizer = writeOnlyAuthorizer{}
			params := json.RawMessage(mcpUpdateParams("old"))
			_, err := NewRPCHandler(server).Handle(context.Background(), nil, &jsonrpc2.Request{Method: methodToolsCall, Params: &params})
			if !enforce {
				if err != nil {
					t.Errorf("update = %v, want success", err)
				}
				conditionaltest.RequireObject(t, store, "old", "original", servertest.ContentType)
				return
			}
			var rpcErr *jsonrpc2.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeForbidden {
				t.Errorf("update = %v, want code %d", err, ErrCodeForbidden)
			}
			conditionaltest.RequireObject(t, store, "old", "original", "text/original")
		})
	}
}

// TestUpdateMetadata_DirectCall: a direct call of the tool needs write and
// overwrite from the server's authorizer.
func TestUpdateMetadata_DirectCall(t *testing.T) {
	for _, denied := range []string{adapters.ActionWrite, adapters.ActionOverwrite} {
		t.Run(denied+" denied", func(t *testing.T) {
			store := seededStore(t)
			server := createTestServer(t, store, ModeHTTP)
			server.config.Authorizer = authorizerFunc(func(_ *adapters.Principal, action string) error {
				if action == denied {
					return adapters.ErrInsufficientPermissions
				}
				return nil
			})
			_, err := server.CallTool(context.Background(), "objstore_update_metadata", map[string]any{
				"key": "old", "metadata": map[string]any{"content_type": servertest.ContentType},
			})
			if !errors.Is(err, common.ErrPermissionDenied) {
				t.Errorf("direct update = %v, want %v", err, common.ErrPermissionDenied)
			}
			conditionaltest.RequireObject(t, store, "old", "original", "text/original")
		})
	}
}

func (writeOnlyAuthorizer) Authorize(_ context.Context, _ *adapters.Principal, action, _ string) error {
	if action == adapters.ActionOverwrite {
		return adapters.ErrInsufficientPermissions
	}
	return nil
}
