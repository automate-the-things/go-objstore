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

package client

import (
	"context"
	"testing"
	"time"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	grpcserver "github.com/jeremyhahn/go-objstore/pkg/server/grpc"
	quicserver "github.com/jeremyhahn/go-objstore/pkg/server/quic"
)

// checkPolicyKeepNewest adds policies through c, whose server uses store. The
// keep-newest count reaches the store and comes back in the list. A policy
// without one has none, and a negative count is refused and changes nothing.
func checkPolicyKeepNewest(t *testing.T, c Client, store common.Storage) {
	t.Helper()
	policy := common.LifecyclePolicy{ID: "keep", Prefix: "db/", Retention: 120 * time.Hour, Action: "delete"}
	for _, count := range []int{3, 0} {
		policy.KeepNewest = count
		if err := c.AddPolicy(context.Background(), policy); err != nil {
			t.Fatalf("AddPolicy with the count %d: %v", count, err)
		}
		held, err := store.GetPolicies()
		if err != nil || len(held) != 1 || held[0] != policy {
			t.Fatalf("stored policies = %+v, %v; want [%+v]", held, err, policy)
		}
		listed, err := c.GetPolicies(context.Background())
		if err != nil || len(listed) != 1 || listed[0] != policy {
			t.Fatalf("listed policies = %+v, %v; want [%+v]", listed, err, policy)
		}
	}

	bad := policy
	bad.KeepNewest = -1
	if err := c.AddPolicy(context.Background(), bad); err == nil {
		t.Error("AddPolicy with the count -1: want an error")
	}
	if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0] != policy {
		t.Errorf("stored policies = %+v, %v; want [%+v]", held, err, policy)
	}
}

func TestRESTClient_PolicyKeepNewest(t *testing.T) {
	c, store := newPolicyRESTClient(t)
	checkPolicyKeepNewest(t, c, store)
}

func TestGRPCClient_PolicyKeepNewest(t *testing.T) {
	store := newPolicyStore(t)
	server, err := grpcserver.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	conn := serveGRPC(t, server)
	t.Cleanup(func() { _ = conn.Close() })
	checkPolicyKeepNewest(t, &GRPCClient{conn: conn, client: objstorepb.NewObjectStoreClient(conn)}, store)
}

func TestQUICClient_PolicyKeepNewest(t *testing.T) {
	store := newPolicyStore(t)
	handler, err := quicserver.NewHandler("", 1<<20, 10*time.Second, 10*time.Second,
		adapters.NewNoOpLogger(), adapters.NewNoOpAuthenticator(), adapters.NewNoOpAuthorizer(), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTP3TestServer(t, handler)
	t.Cleanup(srv.Close)
	checkPolicyKeepNewest(t, newQUICTestClient(t, srv.URL), store)
}

// TestKeepNewestToProto: a count that the int32 field cannot carry is refused
// and not cut.
func TestKeepNewestToProto(t *testing.T) {
	for n, ok := range map[int64]bool{0: true, 1: true, 1<<31 - 1: true, 1 << 31: false, 1<<32 + 1: false, -1: false} {
		if int64(int(n)) != n {
			continue // int has 32 bits here
		}
		got, err := keepNewestToProto(int(n))
		if (err == nil) != ok || (ok && int64(got) != n) {
			t.Errorf("keepNewestToProto(%d) = %d, %v; want it taken: %v", n, got, err, ok)
		}
	}
}
