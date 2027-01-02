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
	"errors"
	"testing"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// keepKeyAuthorizer allows every action except the overwrite of one key.
type keepKeyAuthorizer struct{ key string }

func (a keepKeyAuthorizer) Authorize(_ context.Context, _ *adapters.Principal, action, resource string) error {
	if action == adapters.ActionOverwrite && resource == a.key {
		return errors.New("overwrite refused")
	}
	return nil
}

// TestPut_KeySpelling: a caller that may not overwrite a key cannot replace
// its object under another spelling of the key.
func TestPut_KeySpelling(t *testing.T) {
	puts := map[string]func(objstorepb.ObjectStoreClient, string, string) error{"Put": unaryPut, "PutStream": streamPut}
	for name, put := range puts {
		t.Run(name, func(t *testing.T) {
			store := servertest.NewLocal(t, t.TempDir())
			client := startPutStreamServer(t, store, WithAuthorizer(keepKeyAuthorizer{key: "a/b"}))
			if err := put(client, "a/b", "original"); err != nil {
				t.Fatalf("put new key: %v", err)
			}
			for _, tt := range []struct {
				key  string
				want codes.Code
			}{
				{"a/b", codes.AlreadyExists},
				{"./a/b", codes.InvalidArgument},
				{"a/./b", codes.InvalidArgument},
				{"a//b", codes.InvalidArgument},
				{"a/b/", codes.InvalidArgument},
			} {
				if err := put(client, tt.key, "replaced"); status.Code(err) != tt.want {
					t.Errorf("put %q = %v, want %v", tt.key, err, tt.want)
				}
				conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
			}
			if err := put(client, "a/c", "free"); err != nil {
				t.Errorf("put free key: %v", err)
			}
			conditionaltest.RequireObject(t, store, "a/c", "free", servertest.ContentType)
		})
	}
}

// TestKeyWithColon_NoBackendName: a server without a backend name takes plain
// keys only, for every operation.
func TestKeyWithColon_NoBackendName(t *testing.T) {
	ctx := context.Background()
	store := servertest.NewLocal(t, t.TempDir())
	client := startPutStreamServer(t, store, WithAuthorizer(keepKeyAuthorizer{key: "a/b"}))
	if err := unaryPut(client, "a/b", "original"); err != nil {
		t.Fatalf("put new key: %v", err)
	}

	get := func(key string) error {
		stream, err := client.Get(ctx, &objstorepb.GetRequest{Key: key})
		if err == nil {
			_, err = stream.Recv()
		}
		return err
	}
	list := func(prefix string) error {
		_, err := client.List(ctx, &objstorepb.ListRequest{Prefix: prefix})
		return err
	}
	for _, key := range []string{"default:a/b", "other:a/b", ":a/b"} {
		for name, call := range map[string]func() error{
			"Put":       func() error { return unaryPut(client, key, "replaced") },
			"PutStream": func() error { return streamPut(client, key, "replaced") },
			"Get":       func() error { return get(key) },
			"List":      func() error { return list(key) },
			"Delete": func() error {
				_, err := client.Delete(ctx, &objstorepb.DeleteRequest{Key: key})
				return err
			},
			"Exists": func() error {
				_, err := client.Exists(ctx, &objstorepb.ExistsRequest{Key: key})
				return err
			},
			"GetMetadata": func() error {
				_, err := client.GetMetadata(ctx, &objstorepb.GetMetadataRequest{Key: key})
				return err
			},
			"UpdateMetadata": func() error {
				_, err := client.UpdateMetadata(ctx, &objstorepb.UpdateMetadataRequest{
					Key: key, Metadata: &objstorepb.Metadata{ContentType: "text/other"}})
				return err
			},
			"Archive": func() error {
				_, err := client.Archive(ctx, &objstorepb.ArchiveRequest{Key: key, DestinationType: "local"})
				return err
			},
		} {
			if err := call(); status.Code(err) != codes.InvalidArgument {
				t.Errorf("%s %q = %v, want InvalidArgument", name, key, err)
			}
		}
	}
	conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	if err := get("a/b"); err != nil {
		t.Errorf("Get plain key: %v", err)
	}
	if err := list("a"); err != nil {
		t.Errorf("List plain prefix: %v", err)
	}
}

// TestKeyWithColon_BackendName: a server with a backend name keeps every key in
// that backend. The text before a colon selects nothing, and the facade allows no
// colon in the key itself.
func TestKeyWithColon_BackendName(t *testing.T) {
	store := servertest.NewLocal(t, t.TempDir())
	client := startPutStreamServer(t, store, WithBackend("default"))
	for name, put := range puts {
		if err := put(client, "a/b", "original"); err != nil {
			t.Fatalf("%s plain key: %v", name, err)
		}
		for _, key := range []string{"default:a/b", "other:a/b"} {
			if err := put(client, key, "replaced"); status.Code(err) != codes.InvalidArgument {
				t.Errorf("%s %q = %v, want InvalidArgument", name, key, err)
			}
		}
		conditionaltest.RequireObject(t, store, "a/b", "original", servertest.ContentType)
	}
}
