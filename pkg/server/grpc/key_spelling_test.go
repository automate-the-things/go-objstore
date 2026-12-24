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
