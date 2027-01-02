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
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"google.golang.org/grpc/metadata"
)

// readerOnlyAuthenticator authenticates every request as a principal holding
// only the "reader" role, for exercising authorization enforcement.
type readerOnlyAuthenticator struct{}

func (readerOnlyAuthenticator) AuthenticateHTTP(_ context.Context, _ *http.Request) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Name: "Reader", Type: "user", Roles: []string{"reader"}}, nil
}

func (readerOnlyAuthenticator) AuthenticateGRPC(_ context.Context, _ metadata.MD) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

func (readerOnlyAuthenticator) AuthenticateMTLS(_ context.Context, _ *tls.ConnectionState) (*adapters.Principal, error) {
	return &adapters.Principal{ID: "reader-1", Roles: []string{"reader"}}, nil
}

func newRESTServer(t *testing.T, config *ServerConfig) *Server {
	t.Helper()
	storage := NewMockStorage()
	initTestFacade(t, storage)
	server, err := NewServer(storage, config)
	if err != nil {
		t.Fatalf("Failed to create server: %v", err)
	}
	return server
}

func newRESTServerWithRBAC(t *testing.T) *Server {
	t.Helper()
	return newRESTServerWithRolePermissions(t, map[string][]string{
		"reader": {adapters.ActionRead, adapters.ActionList},
	})
}

// newRESTServerWithRolePermissions builds a server that authenticates every
// request as the "reader" role and authorizes it against the given RBAC map.
func newRESTServerWithRolePermissions(t *testing.T, rolePermissions map[string][]string) *Server {
	t.Helper()
	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	config.Authenticator = readerOnlyAuthenticator{}
	config.Authorizer = adapters.NewRBACAuthorizer(rolePermissions)
	return newRESTServer(t, config)
}

// TestRESTAuthorizationBackwardCompat verifies that the default (NoOp) authorizer
// allows all operations, preserving prior behavior.
func TestRESTAuthorizationBackwardCompat(t *testing.T) {
	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	server := newRESTServer(t, config)
	router := server.Router()

	// PUT (write) must succeed under the allow-all default.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/objects/backcompat-key", strings.NewReader("data"))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Errorf("default authorizer PUT = %d, want %d (body=%s)", w.Code, http.StatusCreated, w.Body.String())
	}
}

// TestRESTAuthorizationEnforced verifies a restrictive RBAC authorizer allows
// permitted actions and forbids others with HTTP 403.
func TestRESTAuthorizationEnforced(t *testing.T) {
	server := newRESTServerWithRBAC(t)
	router := server.Router()

	t.Run("allowed read", func(t *testing.T) {
		// GET on a missing key returns 404, but importantly NOT 403 — the
		// authorizer permitted the read action.
		req := httptest.NewRequest(http.MethodGet, "/api/v1/objects/some-key", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("read should be allowed for reader role, got 403")
		}
	})

	t.Run("denied write", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/objects/some-key", strings.NewReader("data"))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("write should be forbidden for reader role, got %d", w.Code)
		}
	})

	t.Run("denied delete", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/objects/some-key", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("delete should be forbidden for reader role, got %d", w.Code)
		}
	})

	t.Run("denied admin (policies)", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/policies", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("policies (admin) should be forbidden for reader role, got %d", w.Code)
		}
	})

	t.Run("health remains public", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code == http.StatusForbidden {
			t.Errorf("health must remain public, got 403")
		}
	})
}

// TestPutObject_WriteOnly: only a caller with write and overwrite can
// replace an object. The router is built from the exported parts, without
// NewServer, as an embedding program does it.
func TestPutObject_WriteOnly(t *testing.T) {
	want := servertest.Answers{Taken: "409", Unsupported: "501", Forbidden: "403"}
	servertest.Run(t, want, func(t *testing.T, _ common.Storage, authz adapters.Authorizer) servertest.Put {
		put := newRESTPut(t, "", authz)
		return func(key, body string) string { return put(key, strings.NewReader(body)) }
	})
}

// newRESTPut returns the put of a router that serves the facade's backend
// named backend ("" is the default) to a caller with servertest.Role. Each of
// authz gets an AuthorizationMiddleware of its own, in this order.
func newRESTPut(t *testing.T, backend string, authz ...adapters.Authorizer) func(key string, body io.Reader) string {
	t.Helper()
	handler, err := NewHandler(backend)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return newHandlerPut(t, handler, authz...)
}

// newHandlerPut is newRESTPut for a handler the caller made.
func newHandlerPut(t *testing.T, handler *Handler, authz ...adapters.Authorizer) func(key string, body io.Reader) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	logger, audit := adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger()
	router.Use(AuthenticationMiddleware(readerOnlyAuthenticator{}, logger, audit, false))
	for _, a := range authz {
		router.Use(AuthorizationMiddleware(a, logger, audit, false))
	}
	SetupRoutes(router, handler)
	return func(key string, body io.Reader) string {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/objects/"+key, body)
		req.Header.Set("Content-Type", servertest.ContentType)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code == http.StatusCreated {
			return servertest.Stored
		}
		return strconv.Itoa(w.Code)
	}
}

// TestPutObject_TwoAuthorizers: with two authorization middlewares a put
// replaces an object only when both policies grant overwrite, in either order.
func TestPutObject_TwoAuthorizers(t *testing.T) {
	write := servertest.Authorizer(adapters.ActionWrite)
	both := servertest.Authorizer(adapters.ActionWrite, adapters.ActionOverwrite)
	for _, tt := range []struct {
		name         string
		first, last  adapters.Authorizer
		answer, body string
	}{
		{"both grant", both, both, servertest.Stored, "replaced"},
		{"first refuses", write, both, "409", "original"},
		{"last refuses", both, write, "409", "original"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := memory.New()
			servertest.InitFacade(t, map[string]common.Storage{"main": store})
			put := newRESTPut(t, "", tt.first, tt.last)
			if got := put("snap", strings.NewReader("original")); got != servertest.Stored {
				t.Fatalf("put new key = %q, want %q", got, servertest.Stored)
			}
			if got := put("snap", strings.NewReader("replaced")); got != tt.answer {
				t.Errorf("put existing key = %q, want %q", got, tt.answer)
			}
			conditionaltest.RequireObject(t, store, "snap", tt.body, servertest.ContentType)
		})
	}
}

// TestMayOverwrite_Grants: each authorizer is asked about the principal it
// authorized, also when a later middleware replaced the principal.
func TestMayOverwrite_Grants(t *testing.T) {
	first := &adapters.Principal{ID: "first", Roles: []string{"a"}}
	second := &adapters.Principal{ID: "second", Roles: []string{"b"}}
	forA := adapters.NewRBACAuthorizer(map[string][]string{"a": {adapters.ActionOverwrite}})
	forB := adapters.NewRBACAuthorizer(map[string][]string{"b": {adapters.ActionOverwrite}})
	for _, tt := range []struct {
		name      string
		principal *adapters.Principal
		want      bool
	}{
		{"each grants its own principal", second, true},
		{"the second refuses its principal", first, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPut, "/", nil)
			c.Set(principalContextKey, second)
			addAuthzGrant(c, forA, first)
			addAuthzGrant(c, forB, tt.principal)
			if got := mayOverwrite(c, "snap"); got != tt.want {
				t.Errorf("mayOverwrite = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestPutObject_GrantsOutOfReach: a middleware after the authorization cannot
// turn a caller with write only into one that replaces an object.
func TestPutObject_GrantsOutOfReach(t *testing.T) {
	grantsSeen := func(c *gin.Context) any { return c.Request.Context().Value(authzGrantsKey{}) }
	for name, later := range map[string]gin.HandlerFunc{
		"string key overwritten": func(c *gin.Context) { c.Set("authz-grants", nil) },
		"request context replaced": func(c *gin.Context) {
			c.Request = c.Request.WithContext(context.Background())
		},
		"gin keys dropped": func(c *gin.Context) { c.Keys = nil },
		"grants malformed": func(c *gin.Context) {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), authzGrantsKey{}, "all"))
		},
		"grants empty": func(c *gin.Context) {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), authzGrantsKey{}, []authzGrant{}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := memory.New()
			servertest.InitFacade(t, map[string]common.Storage{"main": store})
			handler, err := NewHandler("")
			if err != nil {
				t.Fatalf("NewHandler: %v", err)
			}
			gin.SetMode(gin.TestMode)
			router := gin.New()
			logger, audit := adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger()
			router.Use(AuthenticationMiddleware(readerOnlyAuthenticator{}, logger, audit, false))
			router.Use(AuthorizationMiddleware(servertest.Authorizer(adapters.ActionWrite), logger, audit, false))
			router.Use(func(c *gin.Context) {
				if grantsSeen(c) == nil {
					t.Error("the request context has no grants after the authorization")
				}
				later(c)
			})
			SetupRoutes(router, handler)
			do := func(path, body string) int {
				req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
				req.Header.Set("Content-Type", servertest.ContentType)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w.Code
			}

			if got := do("/api/v1/objects/snap", "original"); got != http.StatusCreated {
				t.Fatalf("put new key = %d, want %d", got, http.StatusCreated)
			}
			if got := do("/api/v1/objects/snap", "replaced"); got != http.StatusConflict {
				t.Errorf("put existing key = %d, want %d", got, http.StatusConflict)
			}
			if got := do("/api/v1/metadata/snap", `{"content_type":"text/other"}`); got != http.StatusForbidden {
				t.Errorf("metadata update = %d, want %d", got, http.StatusForbidden)
			}
			conditionaltest.RequireObject(t, store, "snap", "original", servertest.ContentType)
		})
	}
}

// TestMayOverwrite_NoAuthorization: a router without AuthorizationMiddleware
// has no grants to lose.
func TestMayOverwrite_NoAuthorization(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPut, "/", nil)
	if !mayOverwrite(c, "snap") {
		t.Error("mayOverwrite = false, want true")
	}
}

// TestPutObject_WriteOnly_UnsupportedBackendLeavesBodyUnread: the refusal does
// not wait for the upload.
func TestPutObject_WriteOnly_UnsupportedBackendLeavesBodyUnread(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": servertest.Plain(store)})
	put := newRESTPut(t, "", servertest.Authorizer(adapters.ActionWrite))
	if got := put("key", conditionaltest.UnreadReader(t)); got != "501" {
		t.Errorf("answer = %q, want 501", got)
	}
	conditionaltest.RequireAbsent(t, store, "key")
}

// TestNewHandler_LogsRefusedCreate: a handler from NewHandler, without
// NewServer, writes the warning about a backend without an atomic create.
func TestNewHandler_LogsRefusedCreate(t *testing.T) {
	servertest.InitFacade(t, map[string]common.Storage{"main": servertest.Plain(servertest.NewLocal(t, t.TempDir()))})
	out, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	// The default logger takes os.Stdout when it is made.
	stdout := os.Stdout
	os.Stdout = out
	put := newRESTPut(t, "", servertest.Authorizer(adapters.ActionWrite))
	os.Stdout = stdout

	if got := put("some-key", strings.NewReader("body")); got != "501" {
		t.Errorf("answer = %q, want 501", got)
	}
	logged, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"level":"WARN"`, "Put without the overwrite permission refused", "some-key"} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("log = %q, want %q in it", logged, want)
		}
	}
}

// TestZeroHandler_RefusedCreate: a handler made without NewHandler has no
// logger; a create its backend refuses is still answered with 501.
func TestZeroHandler_RefusedCreate(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": servertest.Plain(store)})
	put := newHandlerPut(t, &Handler{}, servertest.Authorizer(adapters.ActionWrite))
	if got := put("key", strings.NewReader("body")); got != "501" {
		t.Errorf("answer = %q, want 501", got)
	}
	conditionaltest.RequireAbsent(t, store, "key")
}

// TestPutObject_WriteOnly_StoppedUploadPublishesNothing: a body that ends with
// an error leaves the key free for a later create.
func TestPutObject_WriteOnly_StoppedUploadPublishesNothing(t *testing.T) {
	store := memory.New()
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	put := newRESTPut(t, "", servertest.Authorizer(adapters.ActionWrite))
	if got := put("dir/key", conditionaltest.FailingReader(100_000)); got == servertest.Stored {
		t.Error("a stopped upload was answered as stored")
	}
	conditionaltest.RequireAbsent(t, store, "dir/key")
	if got := put("dir/key", strings.NewReader("whole")); got != servertest.Stored {
		t.Errorf("later put = %q, want %q", got, servertest.Stored)
	}
	conditionaltest.RequireObject(t, store, "dir/key", "whole", servertest.ContentType)
}

// TestPutObject_WriteOnly_TwoBackendNamesOneDirectory: two handlers that name
// one directory by different backend names still have one winner per key.
func TestPutObject_WriteOnly_TwoBackendNamesOneDirectory(t *testing.T) {
	servertest.NeedsLocalCreate(t)
	dir := t.TempDir()
	store := servertest.NewLocal(t, dir)
	servertest.InitFacade(t, map[string]common.Storage{"main": store, "second": servertest.NewLocal(t, dir)})
	var puts []servertest.Put
	for i := range 16 {
		put := newRESTPut(t, []string{"main", "second"}[i%2], servertest.Authorizer(adapters.ActionWrite))
		puts = append(puts, func(key, body string) string { return put(key, strings.NewReader(body)) })
	}
	servertest.OneWinner(t, store, "dir/key", "409", puts...)
}

// newRESTServerDenyAll builds a server whose authorizer denies every action,
// for exercising the /metrics authorization default.
func newRESTServerDenyAll(t *testing.T, metricsPublic bool) *Server {
	t.Helper()
	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	config.Authenticator = readerOnlyAuthenticator{}
	// RBAC map with no permissions for the authenticated role denies everything.
	config.Authorizer = adapters.NewRBACAuthorizer(map[string][]string{})
	config.MetricsPublic = metricsPublic
	return newRESTServer(t, config)
}

// TestMetricsRequiresAuthorizationByDefault verifies that /metrics is subject
// to authorization unless MetricsPublic is set.
func TestMetricsRequiresAuthorizationByDefault(t *testing.T) {
	router := newRESTServerDenyAll(t, false).Router()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("GET /metrics with deny-all authorizer = %d, want %d", w.Code, http.StatusForbidden)
	}
}

// TestMetricsPublicFlagExemptsAuthorization verifies that MetricsPublic restores
// the unauthenticated scrape behavior.
func TestMetricsPublicFlagExemptsAuthorization(t *testing.T) {
	router := newRESTServerDenyAll(t, true).Router()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("GET /metrics with MetricsPublic = %d, want %d", w.Code, http.StatusOK)
	}
}

// denyAllAuthenticator rejects every request, simulating a strict
// token-validating authenticator with no credentials supplied.
type denyAllAuthenticator struct{}

func (denyAllAuthenticator) AuthenticateHTTP(_ context.Context, _ *http.Request) (*adapters.Principal, error) {
	return nil, context.DeadlineExceeded // any error denies
}

func (denyAllAuthenticator) AuthenticateGRPC(_ context.Context, _ metadata.MD) (*adapters.Principal, error) {
	return nil, context.DeadlineExceeded
}

func (denyAllAuthenticator) AuthenticateMTLS(_ context.Context, _ *tls.ConnectionState) (*adapters.Principal, error) {
	return nil, context.DeadlineExceeded
}

// TestPublicPathsBypassAuthentication verifies that health (always) and
// /metrics (when MetricsPublic) remain reachable behind an authenticator
// that rejects credential-less requests.
func TestPublicPathsBypassAuthentication(t *testing.T) {
	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	config.Authenticator = denyAllAuthenticator{}
	config.MetricsPublic = true
	router := newRESTServer(t, config).Router()

	for _, path := range []string{"/health", "/metrics"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s behind deny-all authenticator = %d, want 200", path, w.Code)
		}
	}

	// Non-public paths must still be denied.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/objects/k", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("GET object behind deny-all authenticator = %d, want 401", w.Code)
	}
}

// TestIsPublicPath verifies the public-path matrix. Swagger is intentionally
// NOT public: it must require authentication.
func TestIsPublicPath(t *testing.T) {
	tests := []struct {
		path          string
		metricsPublic bool
		want          bool
	}{
		{"/health", false, true},
		{"/swagger/index.html", false, false},
		{"/metrics", false, false},
		{"/metrics", true, true},
		{"/api/v1/objects/key", false, false},
	}
	for _, tt := range tests {
		if got := isPublicPath(tt.path, tt.metricsPublic); got != tt.want {
			t.Errorf("isPublicPath(%q, %v) = %v, want %v", tt.path, tt.metricsPublic, got, tt.want)
		}
	}
}

// TestIsAuthzExemptPath verifies the authorization exemption matrix: all
// public paths are exempt, and swagger is additionally exempt from
// authorization (but not from authentication).
func TestIsAuthzExemptPath(t *testing.T) {
	tests := []struct {
		path          string
		metricsPublic bool
		want          bool
	}{
		{"/health", false, true},
		{"/swagger/index.html", false, true},
		{"/metrics", false, false},
		{"/metrics", true, true},
		{"/api/v1/objects/key", false, false},
	}
	for _, tt := range tests {
		if got := isAuthzExemptPath(tt.path, tt.metricsPublic); got != tt.want {
			t.Errorf("isAuthzExemptPath(%q, %v) = %v, want %v", tt.path, tt.metricsPublic, got, tt.want)
		}
	}
}

// TestSwaggerRequiresAuthentication verifies that /swagger/* is no longer
// exempt from authentication: an authenticator that rejects credential-less
// requests must deny access to the API documentation.
func TestSwaggerRequiresAuthentication(t *testing.T) {
	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	config.Authenticator = denyAllAuthenticator{}
	router := newRESTServer(t, config).Router()

	req := httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("GET /swagger/index.html behind deny-all authenticator = %d, want %d", w.Code, http.StatusUnauthorized)
	}
}

// TestSwaggerExemptFromAuthorization verifies that an authenticated principal
// may reach swagger regardless of RBAC permissions: swagger requires
// authentication but no specific authorization.
func TestSwaggerExemptFromAuthorization(t *testing.T) {
	router := newRESTServerDenyAll(t, false).Router()

	req := httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
		t.Errorf("GET /swagger/index.html for authenticated principal = %d, want neither 401 nor 403", w.Code)
	}
}

// TestRESTListVsReadSeparation verifies that listing the objects collection is
// authorized as ActionList while reading an object is authorized as
// ActionRead, so a principal holding only one of the two permissions cannot
// perform the other operation.
func TestRESTListVsReadSeparation(t *testing.T) {
	listPaths := []string{"/objects", "/api/v1/objects"}
	readPaths := []string{"/objects/some-key", "/api/v1/objects/some-key"}

	t.Run("list-only principal", func(t *testing.T) {
		router := newRESTServerWithRolePermissions(t, map[string][]string{
			"reader": {adapters.ActionList},
		}).Router()

		for _, path := range listPaths {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("GET %s with list-only principal = %d, want %d", path, w.Code, http.StatusOK)
			}
		}

		for _, path := range readPaths {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("GET %s with list-only principal = %d, want %d", path, w.Code, http.StatusForbidden)
			}
		}
	})

	t.Run("read-only principal", func(t *testing.T) {
		router := newRESTServerWithRolePermissions(t, map[string][]string{
			"reader": {adapters.ActionRead},
		}).Router()

		for _, path := range readPaths {
			// A missing key yields 404, but importantly NOT 403 — the
			// authorizer permitted the read action.
			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code == http.StatusForbidden {
				t.Errorf("GET %s with read-only principal = 403, want read permitted", path)
			}
		}

		for _, path := range listPaths {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("GET %s with read-only principal = %d, want %d", path, w.Code, http.StatusForbidden)
			}
		}
	})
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
// a server with authz, and gives back the status and the body of a refusal.
func newMetadataUpdate(t *testing.T, store common.Storage, authz adapters.Authorizer, log auditlog.AuditLogger) func(key string) string {
	t.Helper()
	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	config.Authenticator = readerOnlyAuthenticator{}
	config.Authorizer = authz
	config.AuditLogger = log
	server, err := NewServer(store, config)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return func(key string) string {
		body := strings.NewReader(`{"content_type":"` + servertest.ContentType + `"}`)
		w := httptest.NewRecorder()
		server.Router().ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/metadata/"+key, body))
		if w.Code == http.StatusOK {
			return servertest.Stored
		}
		return strconv.Itoa(w.Code) + " " + w.Body.String()
	}
}

// updateForbidden is the answer of AuthorizationMiddleware to a refused request.
const updateForbidden = `403 {"error":"Forbidden","code":403,"message":"Forbidden"}`

// denialLog keeps the reasons of the recorded authorization failures.
type denialLog struct {
	auditlog.AuditLogger
	reasons []string
}

func (l *denialLog) LogAuthFailure(_ context.Context, userID, principal, _, _, reason string) error {
	l.reasons = append(l.reasons, userID+"/"+principal+": "+reason)
	return nil
}

// TestUpdateMetadata_RefusalIsAudited: the audit log names the caller without
// overwrite, as it does for a refusal of the middleware.
func TestUpdateMetadata_RefusalIsAudited(t *testing.T) {
	store := seededStore(t)
	log := &denialLog{AuditLogger: auditlog.NewNoOpAuditLogger()}
	update := newMetadataUpdate(t, store, servertest.Authorizer(adapters.ActionWrite), log)
	if got := update("old"); got != updateForbidden {
		t.Errorf("update = %q, want %q", got, updateForbidden)
	}
	want := []string{"reader-1/Reader: authorization denied: a metadata update needs the overwrite permission"}
	if !slices.Equal(log.reasons, want) {
		t.Errorf("recorded = %q, want %q", log.reasons, want)
	}
}

// TestUpdateMetadata_WriteOnlyRefused: a caller without overwrite cannot change
// the metadata of an object, and the answer does not tell whether the key has one.
func TestUpdateMetadata_WriteOnlyRefused(t *testing.T) {
	store := seededStore(t)
	update := newMetadataUpdate(t, store, servertest.Authorizer(adapters.ActionWrite), auditlog.NewNoOpAuditLogger())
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
			update := newMetadataUpdate(t, store, servertest.Authorizer(tt.actions...), auditlog.NewNoOpAuditLogger())
			if got := update("old"); got != tt.answer {
				t.Errorf("update = %q, want %q", got, tt.answer)
			}
			conditionaltest.RequireObject(t, store, "old", "original", tt.contentType)
		})
	}
}
