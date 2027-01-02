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
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func ctxWithPrincipal(p adapters.Principal) context.Context {
	return context.WithValue(context.Background(), principalContextKey, p)
}

// TestAuthorizationUnaryInterceptor_NoOpAllowsAll verifies the default NoOp
// authorizer permits every method (backward compatible).
func TestAuthorizationUnaryInterceptor_NoOpAllowsAll(t *testing.T) {
	interceptor := AuthorizationUnaryInterceptor(adapters.NewNoOpAuthorizer(), adapters.NewNoOpLogger())
	ctx := ctxWithPrincipal(adapters.Principal{ID: "u"})

	called := false
	handler := func(context.Context, any) (any, error) { called = true; return "ok", nil }

	for _, method := range []string{
		"/objstore.ObjectStore/Get",
		"/objstore.ObjectStore/Put",
		"/objstore.ObjectStore/Delete",
		"/objstore.ObjectStore/AddPolicy",
	} {
		called = false
		_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method}, handler)
		if err != nil {
			t.Errorf("NoOp authorizer denied %s: %v", method, err)
		}
		if !called {
			t.Errorf("handler not called for %s", method)
		}
	}
}

// TestAuthorizationUnaryInterceptor_RBACEnforced verifies a reader-only RBAC
// authorizer permits read methods and denies others with PermissionDenied.
func TestAuthorizationUnaryInterceptor_RBACEnforced(t *testing.T) {
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"reader": {adapters.ActionRead, adapters.ActionList},
	})
	interceptor := AuthorizationUnaryInterceptor(authz, adapters.NewNoOpLogger())
	ctx := ctxWithPrincipal(adapters.Principal{ID: "r", Roles: []string{"reader"}})
	handler := func(context.Context, any) (any, error) { return "ok", nil }

	t.Run("allowed read", func(t *testing.T) {
		_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/objstore.ObjectStore/Get"}, handler)
		if err != nil {
			t.Errorf("Get should be allowed: %v", err)
		}
	})

	t.Run("denied write", func(t *testing.T) {
		_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/objstore.ObjectStore/Put"}, handler)
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("Put = %v, want PermissionDenied", err)
		}
	})

	t.Run("denied delete", func(t *testing.T) {
		_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/objstore.ObjectStore/Delete"}, handler)
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("Delete = %v, want PermissionDenied", err)
		}
	})

	t.Run("denied admin", func(t *testing.T) {
		_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/objstore.ObjectStore/AddPolicy"}, handler)
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("AddPolicy = %v, want PermissionDenied", err)
		}
	})

	t.Run("missing principal denied", func(t *testing.T) {
		_, err := interceptor(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/objstore.ObjectStore/Get"}, handler)
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("missing principal = %v, want PermissionDenied", err)
		}
	})

	t.Run("health method public", func(t *testing.T) {
		called := false
		h := func(context.Context, any) (any, error) { called = true; return nil, nil }
		_, err := interceptor(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/grpc.health.v1.Health/Check"}, h)
		if err != nil || !called {
			t.Errorf("health should bypass authz, err=%v called=%v", err, called)
		}
	})
}

// TestAuthorizationStreamInterceptor_RBACEnforced verifies stream authorization.
func TestAuthorizationStreamInterceptor_RBACEnforced(t *testing.T) {
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"reader": {adapters.ActionRead, adapters.ActionList},
	})
	interceptor := AuthorizationStreamInterceptor(authz, adapters.NewNoOpLogger())
	ctx := ctxWithPrincipal(adapters.Principal{ID: "r", Roles: []string{"reader"}})
	handler := func(any, grpc.ServerStream) error { return nil }

	t.Run("allowed list", func(t *testing.T) {
		err := interceptor(nil, &mockServerStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: "/objstore.ObjectStore/List"}, handler)
		if err != nil {
			t.Errorf("List should be allowed: %v", err)
		}
	})

	t.Run("denied write", func(t *testing.T) {
		err := interceptor(nil, &mockServerStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: "/objstore.ObjectStore/Put"}, handler)
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("Put stream = %v, want PermissionDenied", err)
		}
	})
}

// TestAuthorization_ObjstoreHealthAnyPrincipal covers #239: the objstore
// Health RPC is open to any authenticated principal, even one with no roles,
// while every other method, known or unknown, still goes through the
// authorizer.
func TestAuthorization_ObjstoreHealthAnyPrincipal(t *testing.T) {
	authz := adapters.NewRBACAuthorizer(map[string][]string{
		"reader": {adapters.ActionRead, adapters.ActionList},
	})
	unary := AuthorizationUnaryInterceptor(authz, adapters.NewNoOpLogger())
	stream := AuthorizationStreamInterceptor(authz, adapters.NewNoOpLogger())
	noRoles := ctxWithPrincipal(adapters.Principal{ID: "nobody"})
	reader := ctxWithPrincipal(adapters.Principal{ID: "r", Roles: []string{"reader"}})
	handler := func(context.Context, any) (any, error) { return "ok", nil }
	streamHandler := func(any, grpc.ServerStream) error { return nil }
	health := objstorepb.ObjectStore_Health_FullMethodName

	unaryCall := func(ctx context.Context, method string) error {
		_, err := unary(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method}, handler)
		return err
	}
	streamCall := func(ctx context.Context, method string) error {
		return stream(nil, &wrappedServerStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: method}, streamHandler)
	}

	for name, call := range map[string]func(context.Context, string) error{"unary": unaryCall, "stream": streamCall} {
		t.Run(name+" no roles may call Health", func(t *testing.T) {
			if err := call(noRoles, health); err != nil {
				t.Errorf("Health with no roles = %v, want nil", err)
			}
		})
		t.Run(name+" no roles refused Put", func(t *testing.T) {
			if err := call(noRoles, objstorepb.ObjectStore_Put_FullMethodName); status.Code(err) != codes.PermissionDenied {
				t.Errorf("Put with no roles = %v, want PermissionDenied", err)
			}
		})
		t.Run(name+" no principal refused Health", func(t *testing.T) {
			if err := call(context.Background(), health); status.Code(err) != codes.PermissionDenied {
				t.Errorf("Health without principal = %v, want PermissionDenied", err)
			}
		})
		t.Run(name+" unknown method needs admin", func(t *testing.T) {
			if err := call(reader, "/objstore.v1.ObjectStore/NoSuchMethod"); status.Code(err) != codes.PermissionDenied {
				t.Errorf("unknown method = %v, want PermissionDenied", err)
			}
		})
		t.Run(name+" Health lookalikes still need admin", func(t *testing.T) {
			for _, m := range []string{
				"/other.v1.ObjectStore/Health",
				"/objstore.v1.ObjectStore/HealthCheck",
				"/evil/objstore.v1.ObjectStore/Health",
			} {
				if err := call(reader, m); status.Code(err) != codes.PermissionDenied {
					t.Errorf("%s = %v, want PermissionDenied", m, err)
				}
			}
		})
	}
}

// TestIsPublicAuthzMethod_ExactServicePrefix checks that only the standard
// health and reflection services skip authorization, matched by service
// prefix rather than by substring (#239).
func TestIsPublicAuthzMethod_ExactServicePrefix(t *testing.T) {
	cases := map[string]bool{
		"/grpc.health.v1.Health/Check":                                   true,
		"/grpc.health.v1.Health/Watch":                                   true,
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo":      true,
		"/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo": true,
		"/objstore.v1.ObjectStore/Health":                                false,
		"/evil.grpc.health.v1.Health/Check":                              false,
		"/x/grpc.health.v1.Health/Check":                                 false,
		"/evil.grpc.reflection.v1.ServerReflection/ServerReflectionInfo": false,
		"/grpc.health.v1.HealthX/Check":                                  false,
		"/grpc.reflection.v1.Other/Method":                               false,
		"/grpc.reflection.foo/Bar":                                       false,
		"/grpc.reflection.v1.ServerReflectionX/ServerReflectionInfo":     false,
	}
	for m, want := range cases {
		if got := isPublicAuthzMethod(m); got != want {
			t.Errorf("isPublicAuthzMethod(%q) = %v, want %v", m, got, want)
		}
	}
}

// grpcAnswers are the refusals of a put over gRPC.
var grpcAnswers = servertest.Answers{
	Taken:       codes.AlreadyExists.String(),
	Unsupported: codes.Unimplemented.String(),
	Forbidden:   codes.PermissionDenied.String(),
}

// grpcAnswer turns the error of a put into a servertest answer.
func grpcAnswer(err error) string {
	if err == nil {
		return servertest.Stored
	}
	return status.Code(err).String()
}

// TestPut_WriteOnly: only a caller with write and overwrite can
// replace an object with Put.
func TestPut_WriteOnly(t *testing.T) {
	for name, install := range authzInstalls {
		t.Run(name, func(t *testing.T) {
			servertest.Run(t, grpcAnswers, func(t *testing.T, store common.Storage, authz adapters.Authorizer) servertest.Put {
				client := startPutStreamServer(t, store,
					append(install(authz), WithAuthenticator(rolesAuthenticator{roles: []string{servertest.Role}}))...)
				return func(key, body string) string {
					return grpcAnswer(unaryPut(client, key, body))
				}
			})
		})
	}
}

// authzInstalls are the ways to give a server a policy: as its authorizer, or
// with the exported interceptors next to the default one, which allows all.
var authzInstalls = map[string]func(adapters.Authorizer) []ServerOption{
	"server authorizer": func(authz adapters.Authorizer) []ServerOption {
		return []ServerOption{WithAuthorizer(authz)}
	},
	"installed interceptors": func(authz adapters.Authorizer) []ServerOption {
		return []ServerOption{
			WithUnaryInterceptor(AuthorizationUnaryInterceptor(authz, adapters.NewNoOpLogger())),
			WithStreamInterceptor(AuthorizationStreamInterceptor(authz, adapters.NewNoOpLogger())),
		}
	},
}

func unaryPut(client objstorepb.ObjectStoreClient, key, body string) error {
	_, err := client.Put(context.Background(), &objstorepb.PutRequest{
		Key: key, Data: []byte(body), Metadata: &objstorepb.Metadata{ContentType: servertest.ContentType},
	})
	return err
}

func streamPut(client objstorepb.ObjectStoreClient, key, body string) error {
	stream, err := client.PutStream(context.Background())
	if err != nil {
		return err
	}
	// A refusal can end the stream before the sends; CloseAndRecv has it.
	_ = stream.Send(&objstorepb.PutStreamRequest{Payload: &objstorepb.PutStreamRequest_Header{
		Header: &objstorepb.PutStreamHeader{Key: key, Metadata: &objstorepb.Metadata{ContentType: servertest.ContentType}},
	}})
	_ = stream.Send(&objstorepb.PutStreamRequest{Payload: &objstorepb.PutStreamRequest_Chunk{Chunk: []byte(body)}})
	_, err = stream.CloseAndRecv()
	return err
}

// startOwnServer registers the service, with the authorizer server, on a
// grpc.Server of the application, whose interceptors ask installed.
func startOwnServer(t *testing.T, store common.Storage, server, installed adapters.Authorizer) objstorepb.ObjectStoreClient {
	t.Helper()
	auth := rolesAuthenticator{roles: []string{servertest.Role}}
	log := adapters.NewNoOpLogger()
	srv, err := newTestServer(t, store, WithAuthorizer(server))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	gs := grpc.NewServer(
		grpc.ChainUnaryInterceptor(AuthenticationUnaryInterceptor(auth, log), AuthorizationUnaryInterceptor(installed, log)),
		grpc.ChainStreamInterceptor(AuthenticationStreamInterceptor(auth, log), AuthorizationStreamInterceptor(installed, log)))
	objstorepb.RegisterObjectStoreServer(gs, srv)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = gs.Serve(ln) }()
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		gs.Stop()
	})
	return objstorepb.NewObjectStoreClient(conn)
}

// puts are the two put calls of the service.
var puts = map[string]func(objstorepb.ObjectStoreClient, string, string) error{"Put": unaryPut, "PutStream": streamPut}

// TestPut_ServerPolicyRefusesWrite: on the application's own grpc.Server an
// interceptor that allows everything does not replace the policy of the
// service. A put that policy refuses stores nothing.
func TestPut_ServerPolicyRefusesWrite(t *testing.T) {
	for policyName, policy := range map[string]adapters.Authorizer{
		"denies everything":   servertest.Authorizer(),
		"grants overwrite":    servertest.Authorizer(adapters.ActionOverwrite),
		"cannot be compared":  uncomparableAuthorizer{},
		"grants another role": adapters.NewRBACAuthorizer(map[string][]string{"other": {adapters.ActionWrite}}),
	} {
		for putName, put := range puts {
			t.Run(policyName+"/"+putName, func(t *testing.T) {
				store := servertest.NewLocal(t, t.TempDir())
				if err := store.PutWithMetadata(context.Background(), "old", strings.NewReader("original"),
					&common.Metadata{ContentType: servertest.ContentType}); err != nil {
					t.Fatalf("seed: %v", err)
				}
				client := startOwnServer(t, store, policy, adapters.NewNoOpAuthorizer())
				for _, key := range []string{"new", "old"} {
					err := put(client, key, "replaced")
					if status.Code(err) != codes.PermissionDenied || status.Convert(err).Message() != "authorization denied" {
						t.Errorf("put %q = %v, want the refusal of the interceptor", key, err)
					}
				}
				conditionaltest.RequireAbsent(t, store, "new")
				conditionaltest.RequireObject(t, store, "old", "original", servertest.ContentType)
			})
		}
	}
}

// countingAuthorizer allows everything and counts the questions about write.
type countingAuthorizer struct{ writes atomic.Int32 }

func (a *countingAuthorizer) Authorize(_ context.Context, _ *adapters.Principal, action, _ string) error {
	if action == adapters.ActionWrite {
		a.writes.Add(1)
	}
	return nil
}

// TestPut_WriteAskedOnce: a put asks the authorizer of the service about write
// exactly once, whether or not its interceptor runs.
func TestPut_WriteAskedOnce(t *testing.T) {
	for name, start := range map[string]func(*testing.T, common.Storage, adapters.Authorizer) objstorepb.ObjectStoreClient{
		"objstore server": func(t *testing.T, store common.Storage, authz adapters.Authorizer) objstorepb.ObjectStoreClient {
			return startPutStreamServer(t, store, WithAuthorizer(authz),
				WithAuthenticator(rolesAuthenticator{roles: []string{servertest.Role}}))
		},
		"own server, its interceptor": func(t *testing.T, store common.Storage, authz adapters.Authorizer) objstorepb.ObjectStoreClient {
			return startOwnServer(t, store, authz, authz)
		},
		"own server, another interceptor": func(t *testing.T, store common.Storage, authz adapters.Authorizer) objstorepb.ObjectStoreClient {
			return startOwnServer(t, store, authz, adapters.NewNoOpAuthorizer())
		},
	} {
		for putName, put := range puts {
			t.Run(name+"/"+putName, func(t *testing.T) {
				authz := &countingAuthorizer{}
				client := start(t, servertest.NewLocal(t, t.TempDir()), authz)
				if err := put(client, "snap", "body"); err != nil {
					t.Fatalf("put: %v", err)
				}
				if n := authz.writes.Load(); n != 1 {
					t.Errorf("asked about write %d times, want 1", n)
				}
			})
		}
	}
}

// TestPut_TwoAuthorizers: with a server authorizer and an installed interceptor,
// a put replaces an object only when both grant overwrite. This also holds when
// the application registers the server on a grpc.Server of its own, where only
// its interceptors run.
func TestPut_TwoAuthorizers(t *testing.T) {
	write := servertest.Authorizer(adapters.ActionWrite)
	both := servertest.Authorizer(adapters.ActionWrite, adapters.ActionOverwrite)
	anyWrite := uncomparableAuthorizer{actions: []string{adapters.ActionWrite}}
	anyBoth := uncomparableAuthorizer{actions: []string{adapters.ActionWrite, adapters.ActionOverwrite}}
	auth := rolesAuthenticator{roles: []string{servertest.Role}}

	starts := map[string]func(*testing.T, common.Storage, adapters.Authorizer, adapters.Authorizer) objstorepb.ObjectStoreClient{
		"objstore server": func(t *testing.T, store common.Storage, server, installed adapters.Authorizer) objstorepb.ObjectStoreClient {
			return startPutStreamServer(t, store, append(authzInstalls["installed interceptors"](installed),
				WithAuthorizer(server), WithAuthenticator(auth))...)
		},
		"own grpc server": startOwnServer,
	}

	for _, tt := range []struct {
		name              string
		server, installed adapters.Authorizer
		want              codes.Code
	}{
		{"both grant", both, both, codes.OK},
		{"server refuses", write, both, codes.AlreadyExists},
		{"interceptor refuses", both, write, codes.AlreadyExists},
		{"both grant, cannot be compared", anyBoth, anyBoth, codes.OK},
		{"server refuses, cannot be compared", anyWrite, anyBoth, codes.AlreadyExists},
		{"interceptor refuses, cannot be compared", anyBoth, anyWrite, codes.AlreadyExists},
	} {
		for startName, start := range starts {
			for putName, put := range puts {
				t.Run(tt.name+"/"+startName+"/"+putName, func(t *testing.T) {
					client := start(t, servertest.NewLocal(t, t.TempDir()), tt.server, tt.installed)
					if err := put(client, "snap", "original"); err != nil {
						t.Fatalf("put new key: %v", err)
					}
					if err := put(client, "snap", "replaced"); status.Code(err) != tt.want {
						t.Fatalf("put existing key = %v, want %v", err, tt.want)
					}
				})
			}
		}
	}
}

// uncomparableAuthorizer cannot be compared with ==.
type uncomparableAuthorizer struct{ actions []string }

func (a uncomparableAuthorizer) Authorize(_ context.Context, _ *adapters.Principal, action, _ string) error {
	if slices.Contains(a.actions, action) {
		return nil
	}
	return adapters.ErrInsufficientPermissions
}

// TestMayOverwrite_Grants: each authorizer is asked about the principal it
// authorized, the server's authorizer about the caller as well, and one that Go
// cannot compare does no harm.
func TestMayOverwrite_Grants(t *testing.T) {
	const key = "snap"
	first := &adapters.Principal{ID: "first", Roles: []string{"a"}}
	second := adapters.Principal{ID: "second", Roles: []string{"b"}}
	forA := adapters.NewRBACAuthorizer(map[string][]string{"a": {adapters.ActionOverwrite}})
	forB := adapters.NewRBACAuthorizer(map[string][]string{"b": {adapters.ActionOverwrite}})

	forBoth := adapters.NewRBACAuthorizer(map[string][]string{
		"a": {adapters.ActionOverwrite}, "b": {adapters.ActionOverwrite},
	})

	server := &Server{opts: &ServerOptions{Authorizer: forBoth}}
	ctx := withAuthzGrant(ctxWithPrincipal(second), nil, forBoth, first)
	if !server.mayOverwrite(withAuthzGrant(ctx, nil, forB, &second), key) {
		t.Error("each authorizer grants its own principal, and the server's the caller; want true")
	}
	if server.mayOverwrite(withAuthzGrant(ctx, nil, forB, first), key) {
		t.Error("the second authorizer refuses its principal; want false")
	}

	server = &Server{opts: &ServerOptions{Authorizer: forA}}
	if server.mayOverwrite(withAuthzGrant(ctxWithPrincipal(second), nil, forA, first), key) {
		t.Error("the server's authorizer grants another principal and refuses the caller; want false")
	}

	authz := uncomparableAuthorizer{actions: []string{adapters.ActionOverwrite}}
	server = &Server{opts: &ServerOptions{Authorizer: authz}}
	if !server.mayOverwrite(withAuthzGrant(ctxWithPrincipal(second), nil, authz, &second), key) {
		t.Error("uncomparable authorizer grants; want true")
	}
}

// resourceAuthorizer allows what its function allows. Go cannot compare it.
type resourceAuthorizer struct {
	allow func(action, resource string) bool
}

func (a resourceAuthorizer) Authorize(_ context.Context, _ *adapters.Principal, action, resource string) error {
	if a.allow(action, resource) {
		return nil
	}
	return adapters.ErrInsufficientPermissions
}

// writeObjectOnly allows write on the resource the interceptors ask about, and
// refuses every key.
func writeObjectOnly(action, resource string) bool {
	return action == adapters.ActionWrite && resource == resourceObject
}

// TestPut_OwnGrantCoversKey: the grant of the interceptor covers the write, so
// an authorizer that refuses the key itself still lets a server create objects,
// also when Go cannot compare it.
func TestPut_OwnGrantCoversKey(t *testing.T) {
	for installName, install := range authzInstalls {
		for putName, put := range puts {
			t.Run(installName+"/"+putName, func(t *testing.T) {
				store := servertest.NewLocal(t, t.TempDir())
				client := startPutStreamServer(t, store, append(install(resourceAuthorizer{allow: writeObjectOnly}),
					WithAuthenticator(rolesAuthenticator{roles: []string{servertest.Role}}))...)
				if err := put(client, "new", "body"); err != nil {
					t.Fatalf("put: %v", err)
				}
				conditionaltest.RequireObject(t, store, "new", "body", servertest.ContentType)
			})
		}
	}
}

// TestPut_SameTypeOtherPolicy: on the application's own grpc.Server the grant of
// an installed authorizer does not count for the server's authorizer because
// both have one Go type.
func TestPut_SameTypeOtherPolicy(t *testing.T) {
	for putName, put := range puts {
		t.Run(putName, func(t *testing.T) {
			store := servertest.NewLocal(t, t.TempDir())
			client := startOwnServer(t, store, resourceAuthorizer{allow: func(string, string) bool { return false }},
				resourceAuthorizer{allow: func(string, string) bool { return true }})
			if err := put(client, "new", "body"); status.Code(err) != codes.PermissionDenied {
				t.Errorf("put = %v, want PermissionDenied", err)
			}
			conditionaltest.RequireAbsent(t, store, "new")
		})
	}
}

// TestPut_OwnServerResourcePolicy: on the application's own grpc.Server an
// authorizer that Go cannot compare is asked about write on the resource the
// interceptors ask about, and about overwrite on the key.
func TestPut_OwnServerResourcePolicy(t *testing.T) {
	allowAll := func(string, string) bool { return true }
	overwriteOld := func(action, resource string) bool {
		return action == adapters.ActionOverwrite && resource == "old"
	}
	writeAndOverwriteOld := func(action, resource string) bool {
		return writeObjectOnly(action, resource) || overwriteOld(action, resource)
	}
	for _, tt := range []struct {
		name              string
		server, installed func(action, resource string) bool
		wantNew, wantOld  codes.Code
	}{
		{"write", writeObjectOnly, writeObjectOnly, codes.OK, codes.AlreadyExists},
		{"write and overwrite", writeAndOverwriteOld, writeAndOverwriteOld, codes.OK, codes.OK},
		{"no write", overwriteOld, overwriteOld, codes.PermissionDenied, codes.PermissionDenied},
		{"write, interceptor allows all", writeObjectOnly, allowAll, codes.OK, codes.AlreadyExists},
		{"no write, interceptor allows all", overwriteOld, allowAll, codes.PermissionDenied, codes.PermissionDenied},
	} {
		for putName, put := range puts {
			t.Run(tt.name+"/"+putName, func(t *testing.T) {
				store := servertest.NewLocal(t, t.TempDir())
				if err := store.PutWithMetadata(context.Background(), "old", strings.NewReader("original"),
					&common.Metadata{ContentType: servertest.ContentType}); err != nil {
					t.Fatalf("seed: %v", err)
				}
				client := startOwnServer(t, store, resourceAuthorizer{allow: tt.server}, resourceAuthorizer{allow: tt.installed})

				if err := put(client, "new", "body"); status.Code(err) != tt.wantNew {
					t.Errorf("put new key = %v, want %v", err, tt.wantNew)
				}
				if tt.wantNew == codes.OK {
					conditionaltest.RequireObject(t, store, "new", "body", servertest.ContentType)
				} else {
					conditionaltest.RequireAbsent(t, store, "new")
				}

				if err := put(client, "old", "replaced"); status.Code(err) != tt.wantOld {
					t.Errorf("put existing key = %v, want %v", err, tt.wantOld)
				}
				old := "original"
				if tt.wantOld == codes.OK {
					old = "replaced"
				}
				conditionaltest.RequireObject(t, store, "old", old, servertest.ContentType)
			})
		}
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

// updateMetadata updates the metadata of key and returns the code and the message
// of a refusal.
func updateMetadata(client objstorepb.ObjectStoreClient, key string) string {
	_, err := client.UpdateMetadata(context.Background(), &objstorepb.UpdateMetadataRequest{
		Key: key, Metadata: &objstorepb.Metadata{ContentType: servertest.ContentType},
	})
	if err == nil {
		return servertest.Stored
	}
	return status.Code(err).String() + " " + status.Convert(err).Message()
}

// updateForbidden is the answer of the interceptors to a refused request.
const updateForbidden = "PermissionDenied authorization denied"

// TestUpdateMetadata_WriteOnlyRefused: a caller without overwrite cannot change
// the metadata of an object, and the answer does not tell whether the key has one.
func TestUpdateMetadata_WriteOnlyRefused(t *testing.T) {
	for name, install := range authzInstalls {
		t.Run(name, func(t *testing.T) {
			store := seededStore(t)
			client := startPutStreamServer(t, store, append(install(servertest.Authorizer(adapters.ActionWrite)),
				WithAuthenticator(rolesAuthenticator{roles: []string{servertest.Role}}))...)
			for _, key := range []string{"old", "absent"} {
				if got := updateMetadata(client, key); got != updateForbidden {
					t.Errorf("update of %q = %q, want %q", key, got, updateForbidden)
				}
			}
			conditionaltest.RequireObject(t, store, "old", "original", "text/original")
			conditionaltest.RequireAbsent(t, store, "absent")
		})
	}
}

// TestUpdateMetadata_WithOverwrite: write and overwrite together change the
// metadata, overwrite alone does not.
func TestUpdateMetadata_WithOverwrite(t *testing.T) {
	for name, install := range authzInstalls {
		for _, tt := range []struct {
			name                string
			actions             []string
			answer, contentType string
		}{
			{"write and overwrite", []string{adapters.ActionWrite, adapters.ActionOverwrite}, servertest.Stored, servertest.ContentType},
			{"overwrite alone", []string{adapters.ActionOverwrite}, updateForbidden, "text/original"},
		} {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				store := seededStore(t)
				client := startPutStreamServer(t, store, append(install(servertest.Authorizer(tt.actions...)),
					WithAuthenticator(rolesAuthenticator{roles: []string{servertest.Role}}))...)
				if got := updateMetadata(client, "old"); got != tt.answer {
					t.Errorf("update = %q, want %q", got, tt.answer)
				}
				conditionaltest.RequireObject(t, store, "old", "original", tt.contentType)
			})
		}
	}
}

// TestUpdateMetadata_ServerPolicyRefuses: on an application's own grpc.Server the
// server's authorizer must allow the write and the overwrite, whatever the
// installed interceptors allow.
func TestUpdateMetadata_ServerPolicyRefuses(t *testing.T) {
	for name, policy := range map[string]adapters.Authorizer{
		"write only":         servertest.Authorizer(adapters.ActionWrite),
		"overwrite only":     servertest.Authorizer(adapters.ActionOverwrite),
		"cannot be compared": uncomparableAuthorizer{},
	} {
		t.Run(name, func(t *testing.T) {
			store := seededStore(t)
			client := startOwnServer(t, store, policy, adapters.NewNoOpAuthorizer())
			if got := updateMetadata(client, "old"); got != updateForbidden {
				t.Errorf("update = %q, want %q", got, updateForbidden)
			}
			conditionaltest.RequireObject(t, store, "old", "original", "text/original")
		})
	}
}
