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
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
	"google.golang.org/grpc/metadata"
)

// readerAuthenticator authenticates every request as a principal holding only
// the "reader" role. Unix transport carries no credentials, so the principal is
// returned unconditionally from the HTTP entrypoint used by the handler.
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

// TestUnixAuthorizationBackwardCompat verifies the default (NoOp) authorizer
// allows all operations, preserving prior behavior.
func TestUnixAuthorizationBackwardCompat(t *testing.T) {
	// createTestHandler initializes the facade and uses NoOp auth/authz.
	handler := createTestHandler(t, NewMockStorage())

	resp := handler.Handle(context.Background(), &Request{
		JSONRPC: jsonRPCVersion,
		Method:  MethodList,
		ID:      1,
	})
	if resp.Error != nil {
		t.Errorf("default authorizer denied list: %+v", resp.Error)
	}
}

// TestUnixAuthorizationEnforced verifies a restrictive RBAC authorizer allows
// read/list and forbids write/delete/admin with the forbidden JSON-RPC code.
func TestUnixAuthorizationEnforced(t *testing.T) {
	// Initialize the facade via the shared helper, then build a handler with a
	// restrictive authorizer.
	_ = createTestHandler(t, NewMockStorage())
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"reader": {adapters.ActionRead, adapters.ActionList},
	})
	handler := NewHandler("", &mockLogger{}, readerAuthenticator{}, authz)

	allowed := func(t *testing.T, method string) {
		resp := handler.Handle(context.Background(), &Request{JSONRPC: jsonRPCVersion, Method: method, ID: 1})
		if resp.Error != nil && resp.Error.Code == ErrCodeForbidden {
			t.Errorf("%s should be allowed, got forbidden", method)
		}
	}
	denied := func(t *testing.T, method string) {
		resp := handler.Handle(context.Background(), &Request{JSONRPC: jsonRPCVersion, Method: method, ID: 1})
		if resp.Error == nil || resp.Error.Code != ErrCodeForbidden {
			t.Errorf("%s should be forbidden, got %+v", method, resp.Error)
		}
	}

	t.Run("allowed list", func(t *testing.T) { allowed(t, MethodList) })
	t.Run("denied delete", func(t *testing.T) { denied(t, MethodDelete) })
	t.Run("denied add_policy", func(t *testing.T) { denied(t, MethodAddPolicy) })
	t.Run("denied trigger_replication", func(t *testing.T) { denied(t, MethodTriggerRepl) })

	t.Run("health public", func(t *testing.T) {
		resp := handler.Handle(context.Background(), &Request{JSONRPC: jsonRPCVersion, Method: MethodHealth, ID: 1})
		if resp.Error != nil {
			t.Errorf("health must remain public, got %+v", resp.Error)
		}
	})
}

// rpcAnswers are the refusals of a put over the Unix socket.
var rpcAnswers = servertest.Answers{
	Taken:       strconv.Itoa(int(jsonrpc.CodeAlreadyExists)),
	Unsupported: strconv.Itoa(int(jsonrpc.CodeUnimplemented)),
	Forbidden:   strconv.Itoa(int(ErrCodeForbidden)),
}

// unixPutRequest returns the request that puts body at key.
func unixPutRequest(key, body string) *Request {
	params, err := json.Marshal(PutParams{
		Key:      key,
		Data:     base64.StdEncoding.EncodeToString([]byte(body)),
		Metadata: &MetadataParams{ContentType: servertest.ContentType},
	})
	if err != nil {
		panic(err)
	}
	return &Request{JSONRPC: jsonRPCVersion, Method: MethodPut, Params: params, ID: 1}
}

// TestUnixPut_WriteOnly: only a caller with write and overwrite can
// replace an object.
func TestUnixPut_WriteOnly(t *testing.T) {
	servertest.Run(t, rpcAnswers, func(_ *testing.T, _ common.Storage, authz adapters.Authorizer) servertest.Put {
		handler := NewHandler("", &mockLogger{}, readerAuthenticator{}, authz)
		return func(key, body string) string {
			resp := handler.Handle(context.Background(), unixPutRequest(key, body))
			if resp.Error == nil {
				return servertest.Stored
			}
			return strconv.Itoa(int(resp.Error.Code))
		}
	})
}

// changingAuthenticator returns a principal with the write role on its first
// call and one with the overwrite role on every later call.
type changingAuthenticator struct {
	readerAuthenticator
	calls int
}

func (a *changingAuthenticator) AuthenticateHTTP(_ context.Context, _ *http.Request) (*adapters.Principal, error) {
	a.calls++
	if a.calls == 1 {
		return &adapters.Principal{ID: "writer", Roles: []string{"writer"}}, nil
	}
	return &adapters.Principal{ID: "overwriter", Roles: []string{"overwriter"}}, nil
}

// TestUnixPutUsesOnePrincipal verifies the write and the overwrite check of a
// put use the same principal: the authenticator runs once per request.
func TestUnixPutUsesOnePrincipal(t *testing.T) {
	storage := servertest.NewLocal(t, t.TempDir())
	_ = createTestHandler(t, storage)
	if err := storage.PutWithMetadata(context.Background(), "snap", strings.NewReader("original"),
		&common.Metadata{ContentType: "text/original"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	authn := &changingAuthenticator{}
	handler := NewHandler("", &mockLogger{}, authn, adapters.NewRBACAuthorizer(map[string][]string{
		"writer":     {adapters.ActionWrite},
		"overwriter": {adapters.ActionOverwrite},
	}))

	resp := handler.Handle(context.Background(), unixPutRequest("snap", "replaced"))
	if resp.Error == nil || resp.Error.Code != jsonrpc.CodeAlreadyExists {
		t.Errorf("put = %+v, want already exists", resp.Error)
	}
	if authn.calls != 1 {
		t.Errorf("authenticator calls = %d, want 1", authn.calls)
	}
	conditionaltest.RequireObject(t, storage, "snap", "original", "text/original")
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
// a handler with authz, and gives back the code and the message of a refusal.
func newMetadataUpdate(authz adapters.Authorizer) func(key string) string {
	handler := NewHandler("", &mockLogger{}, readerAuthenticator{}, authz)
	return func(key string) string {
		params := json.RawMessage(`{"key":"` + key + `","metadata":{"content_type":"` + servertest.ContentType + `"}}`)
		resp := handler.Handle(context.Background(), &Request{JSONRPC: jsonRPCVersion, Method: MethodUpdateMetadata, Params: params, ID: 1})
		if resp.Error == nil {
			return servertest.Stored
		}
		return strconv.Itoa(int(resp.Error.Code)) + " " + resp.Error.Message
	}
}

// updateForbidden is the answer of the gate to a refused request.
var updateForbidden = strconv.Itoa(int(ErrCodeForbidden)) + " forbidden"

// TestUpdateMetadata_WriteOnlyRefused: a caller without overwrite cannot change
// the metadata of an object, and the answer does not tell whether the key has one.
func TestUpdateMetadata_WriteOnlyRefused(t *testing.T) {
	store := seededStore(t)
	update := newMetadataUpdate(servertest.Authorizer(adapters.ActionWrite))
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
			update := newMetadataUpdate(servertest.Authorizer(tt.actions...))
			if got := update("old"); got != tt.answer {
				t.Errorf("update = %q, want %q", got, tt.answer)
			}
			conditionaltest.RequireObject(t, store, "old", "original", tt.contentType)
		})
	}
}
