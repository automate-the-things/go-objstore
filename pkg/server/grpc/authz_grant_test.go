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

package grpc

import (
	"context"
	"io"
	"testing"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// withAuthzGrant returns ctx with the grant of an interceptor that let
// principal make a put.
func withAuthzGrant(ctx context.Context, owner *Server, authorizer adapters.Authorizer, principal *adapters.Principal) context.Context {
	return addAuthzGrant(ctx, authzGrant{
		owner: owner, authorizer: authorizer, principal: principal,
		action: adapters.ActionWrite, resource: resourceObject,
	})
}

// putStreamOf is the server side of a PutStream call that sends messages.
type putStreamOf struct {
	grpc.ServerStream
	ctx      context.Context
	messages []*objstorepb.PutStreamRequest
}

func (s *putStreamOf) Context() context.Context                     { return s.ctx }
func (s *putStreamOf) SendHeader(metadata.MD) error                 { return nil }
func (s *putStreamOf) SendAndClose(_ *objstorepb.PutResponse) error { return nil }

func (s *putStreamOf) Recv() (*objstorepb.PutStreamRequest, error) {
	if len(s.messages) == 0 {
		return nil, io.EOF
	}
	first := s.messages[0]
	s.messages = s.messages[1:]
	return first, nil
}

// directPuts call the put handlers of a server without its interceptors.
var directPuts = map[string]func(ctx context.Context, s *Server, key string) error{
	"Put": func(ctx context.Context, s *Server, key string) error {
		_, err := s.Put(ctx, &objstorepb.PutRequest{Key: key, Data: []byte("body")})
		return err
	},
	"PutStream": func(ctx context.Context, s *Server, key string) error {
		return s.PutStream(&putStreamOf{ctx: ctx, messages: []*objstorepb.PutStreamRequest{
			{Payload: &objstorepb.PutStreamRequest_Header{Header: &objstorepb.PutStreamHeader{Key: key}}},
			{Payload: &objstorepb.PutStreamRequest_Chunk{Chunk: []byte("body")}},
		}})
	},
}

// authorizedContexts return the context a handler gets for a call of method,
// which the interceptor of kind lets pass.
var authorizedContexts = map[string]func(t *testing.T, ctx context.Context, owner *Server, authz adapters.Authorizer, method string) context.Context{
	"unary": func(t *testing.T, ctx context.Context, owner *Server, authz adapters.Authorizer, method string) context.Context {
		t.Helper()
		var got context.Context
		_, err := authorizationUnaryInterceptor(owner, authz, adapters.NewNoOpLogger())(ctx, nil,
			&grpc.UnaryServerInfo{FullMethod: method},
			func(ctx context.Context, _ any) (any, error) { got = ctx; return struct{}{}, nil })
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return got
	},
	"stream": func(t *testing.T, ctx context.Context, owner *Server, authz adapters.Authorizer, method string) context.Context {
		t.Helper()
		var got context.Context
		err := authorizationStreamInterceptor(owner, authz, adapters.NewNoOpLogger())(nil, &putStreamOf{ctx: ctx},
			&grpc.StreamServerInfo{FullMethod: method},
			func(_ any, ss grpc.ServerStream) error { got = ss.Context(); return nil })
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return got
	},
}

// TestPut_GrantOfAnotherCall: the grant of a call that is not a put, or of a
// put by another principal, does not stand in for the write question when the
// handler is called with its context.
func TestPut_GrantOfAnotherCall(t *testing.T) {
	reader := adapters.Principal{ID: "reader", Roles: []string{"reader"}}
	writer := adapters.Principal{ID: "writer", Roles: []string{"writer"}}
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"reader": {adapters.ActionRead},
		"writer": {adapters.ActionWrite},
	})

	for _, tt := range []struct {
		name    string
		granted adapters.Principal
		method  string
		caller  adapters.Principal
		want    codes.Code
	}{
		{"read", reader, objstorepb.ObjectStore_Get_FullMethodName, reader, codes.PermissionDenied},
		{"put of another principal", writer, objstorepb.ObjectStore_Put_FullMethodName, reader, codes.PermissionDenied},
		{"put", writer, objstorepb.ObjectStore_Put_FullMethodName, writer, codes.OK},
	} {
		for kind, authorized := range authorizedContexts {
			for _, own := range []bool{true, false} {
				for putName, put := range directPuts {
					name := tt.name + "/" + kind + "/installed interceptor/" + putName
					if own {
						name = tt.name + "/" + kind + "/own interceptor/" + putName
					}
					t.Run(name, func(t *testing.T) {
						store := servertest.NewLocal(t, t.TempDir())
						srv, err := newTestServer(t, store, WithAuthorizer(authz))
						if err != nil {
							t.Fatalf("NewServer: %v", err)
						}
						var owner *Server
						if own {
							owner = srv
						}
						ctx := authorized(t, ctxWithPrincipal(tt.granted), owner, authz, tt.method)
						ctx = context.WithValue(ctx, principalContextKey, tt.caller)

						if err := put(ctx, srv, "key"); status.Code(err) != tt.want {
							t.Errorf("put = %v, want %v", err, tt.want)
						}
						if tt.want != codes.OK {
							conditionaltest.RequireAbsent(t, store, "key")
						}
					})
				}
			}
		}
	}
}

// TestMayOverwrite_GrantOfRead: a read grant of the server's authorizer does
// not stand in for the question whether the caller may overwrite.
func TestMayOverwrite_GrantOfRead(t *testing.T) {
	admin := adapters.Principal{ID: "admin", Roles: []string{"admin"}}
	writer := adapters.Principal{ID: "writer", Roles: []string{"writer"}}
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"admin":  {adapters.ActionRead, adapters.ActionOverwrite},
		"writer": {adapters.ActionWrite},
	})
	srv := &Server{opts: &ServerOptions{Authorizer: authz}}

	for kind, authorized := range authorizedContexts {
		t.Run(kind, func(t *testing.T) {
			ctx := authorized(t, ctxWithPrincipal(admin), srv, authz, objstorepb.ObjectStore_Get_FullMethodName)
			if !srv.mayOverwrite(ctx, "key") {
				t.Error("the caller may overwrite; want true")
			}
			if srv.mayOverwrite(context.WithValue(ctx, principalContextKey, writer), "key") {
				t.Error("the caller may not overwrite; want false")
			}
		})
	}
}
