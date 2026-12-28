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
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// retentionPolicyServer passes on the retention of each AddPolicy call.
type retentionPolicyServer struct {
	mockGRPCServer
	sent chan<- int64
}

func (s *retentionPolicyServer) AddPolicy(_ context.Context, req *objstorepb.AddPolicyRequest) (*objstorepb.AddPolicyResponse, error) {
	s.sent <- req.GetPolicy().GetRetentionSeconds()
	return &objstorepb.AddPolicyResponse{}, nil
}

// retentionHandler passes on the retention of each request to add a policy.
func retentionHandler(sent chan<- int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RetentionSeconds int64 `json:"retention_seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sent <- body.RetentionSeconds
	}
}

// TestClients_AddPolicy_RetentionInWholeSeconds: every client sends the
// retention as whole seconds, so it refuses a fraction before it sends
// anything. A retention of whole seconds arrives unchanged.
func TestClients_AddPolicy_RetentionInWholeSeconds(t *testing.T) {
	for name, open := range map[string]func(t *testing.T, sent chan<- int64) Client{
		"rest": func(t *testing.T, sent chan<- int64) Client {
			srv := newMockServer(retentionHandler(sent))
			t.Cleanup(srv.Close)
			return newRESTClient(srv.URL)
		},
		"quic": func(t *testing.T, sent chan<- int64) Client {
			srv := newHTTP3TestServer(t, retentionHandler(sent))
			t.Cleanup(srv.Close)
			return newQUICTestClient(t, srv.URL)
		},
		"grpc": func(t *testing.T, sent chan<- int64) Client {
			conn := serveGRPC(t, &retentionPolicyServer{sent: sent})
			t.Cleanup(func() { _ = conn.Close() })
			return &GRPCClient{conn: conn, client: objstorepb.NewObjectStoreClient(conn)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			sent := make(chan int64, 8)
			c := open(t, sent)
			policy := common.LifecyclePolicy{ID: "p1", Prefix: "logs/", Action: "delete"}
			for _, retention := range []time.Duration{1500 * time.Millisecond, time.Hour + time.Nanosecond, 500 * time.Millisecond} {
				policy.Retention = retention
				if err := c.AddPolicy(context.Background(), policy); !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("AddPolicy with retention %s = %v, want ErrInvalidArgument", retention, err)
				}
			}
			if got := len(sent); got != 0 {
				t.Fatalf("%d requests sent, want none", got)
			}
			policy.Retention = 90 * time.Second
			if err := c.AddPolicy(context.Background(), policy); err != nil {
				t.Fatalf("AddPolicy with retention %s: %v", policy.Retention, err)
			}
			if got := len(sent); got != 1 {
				t.Fatalf("%d requests sent, want one", got)
			}
			if got := <-sent; got != 90 {
				t.Errorf("sent retention = %d seconds, want 90", got)
			}
		})
	}
}
