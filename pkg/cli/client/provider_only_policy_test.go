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
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// countingPolicyServer counts the AddPolicy calls that reach it.
type countingPolicyServer struct {
	mockGRPCServer
	requests *atomic.Int32
}

func (s *countingPolicyServer) AddPolicy(context.Context, *objstorepb.AddPolicyRequest) (*objstorepb.AddPolicyResponse, error) {
	s.requests.Add(1)
	return &objstorepb.AddPolicyResponse{}, nil
}

// TestClients_AddPolicy_RefusesProviderOnly: no client sends a ProviderOnly
// policy, since the request would lose the mark. The same policy without the
// mark reaches the server.
func TestClients_AddPolicy_RefusesProviderOnly(t *testing.T) {
	for name, open := range map[string]func(t *testing.T, requests *atomic.Int32) Client{
		"rest": func(t *testing.T, requests *atomic.Int32) Client {
			srv := newMockServer(func(http.ResponseWriter, *http.Request) { requests.Add(1) })
			t.Cleanup(srv.Close)
			return newRESTClient(srv.URL)
		},
		"quic": func(t *testing.T, requests *atomic.Int32) Client {
			srv := newHTTP3TestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			t.Cleanup(srv.Close)
			return newQUICTestClient(t, srv.URL)
		},
		"grpc": func(t *testing.T, requests *atomic.Int32) Client {
			conn := serveGRPC(t, &countingPolicyServer{requests: requests})
			t.Cleanup(func() { _ = conn.Close() })
			return &GRPCClient{conn: conn, client: objstorepb.NewObjectStoreClient(conn)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			c := open(t, &requests)
			policy := common.LifecyclePolicy{ID: "tagged", Prefix: "logs/", Retention: time.Hour, Action: "delete", ProviderOnly: true}
			if err := c.AddPolicy(context.Background(), policy); !errors.Is(err, common.ErrProviderOnlyPolicy) {
				t.Errorf("AddPolicy = %v, want ErrProviderOnlyPolicy", err)
			}
			if got := requests.Load(); got != 0 {
				t.Errorf("%d requests sent, want none", got)
			}
			policy.ProviderOnly = false
			if err := c.AddPolicy(context.Background(), policy); err != nil {
				t.Errorf("AddPolicy without the mark: %v", err)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("%d requests sent, want one", got)
			}
		})
	}
}
