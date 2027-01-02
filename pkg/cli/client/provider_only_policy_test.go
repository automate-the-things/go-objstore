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
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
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

// TestClients_AddPolicy_RefusesUnwritablePolicy: no client sends a policy
// without a retention, nor one that is marked because it does not state its rule
// in full. The plain policy reaches the server.
func TestClients_AddPolicy_RefusesUnwritablePolicy(t *testing.T) {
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
			policy := common.LifecyclePolicy{ID: "tagged", Prefix: "logs/", Action: "delete"}
			if err := c.AddPolicy(context.Background(), policy); !errors.Is(err, common.ErrInvalidRetention) {
				t.Errorf("AddPolicy = %v, want ErrInvalidRetention", err)
			}
			policy.Retention = time.Hour
			marked := policy
			providerrule.Mark(&marked)
			if err := c.AddPolicy(context.Background(), marked); !errors.Is(err, common.ErrProviderOnlyPolicy) {
				t.Errorf("AddPolicy of a marked policy = %v, want ErrProviderOnlyPolicy", err)
			}
			if got := requests.Load(); got != 0 {
				t.Errorf("%d requests sent, want none", got)
			}
			if err := c.AddPolicy(context.Background(), policy); err != nil {
				t.Errorf("AddPolicy with a retention: %v", err)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("%d requests sent, want one", got)
			}
		})
	}
}

// listingPolicyServer lists one policy only the provider can apply and one plain
// policy, and counts the AddPolicy calls that reach it.
type listingPolicyServer struct{ countingPolicyServer }

func (s *listingPolicyServer) GetPolicies(context.Context, *objstorepb.GetPoliciesRequest) (*objstorepb.GetPoliciesResponse, error) {
	return &objstorepb.GetPoliciesResponse{Success: true, Policies: []*objstorepb.LifecyclePolicy{
		{Id: "tagged", Prefix: "logs/", RetentionSeconds: 3600, Action: "delete", ProviderOnly: true},
		{Id: "plain", Prefix: "tmp/", RetentionSeconds: 3600, Action: "delete"},
	}}, nil
}

// TestClients_ListedPolicyKeepsProviderOnlyMark: a listed policy that only the
// provider can apply keeps its mark, so no client sends it again, not even under
// another ID. A plain policy can be added again.
func TestClients_ListedPolicyKeepsProviderOnlyMark(t *testing.T) {
	overHTTP := func(requests *atomic.Int32) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				requests.Add(1)
				return
			}
			_, _ = io.WriteString(w, `{"policies":[`+
				`{"id":"tagged","prefix":"logs/","retention_seconds":3600,"action":"delete","provider_only":true},`+
				`{"id":"plain","prefix":"tmp/","retention_seconds":3600,"action":"delete"}],"count":2}`)
		}
	}
	for name, open := range map[string]func(t *testing.T, requests *atomic.Int32) Client{
		"rest": func(t *testing.T, requests *atomic.Int32) Client {
			srv := newMockServer(overHTTP(requests))
			t.Cleanup(srv.Close)
			return newRESTClient(srv.URL)
		},
		"quic": func(t *testing.T, requests *atomic.Int32) Client {
			srv := newHTTP3TestServer(t, overHTTP(requests))
			t.Cleanup(srv.Close)
			return newQUICTestClient(t, srv.URL)
		},
		"grpc": func(t *testing.T, requests *atomic.Int32) Client {
			conn := serveGRPC(t, &listingPolicyServer{countingPolicyServer{requests: requests}})
			t.Cleanup(func() { _ = conn.Close() })
			return &GRPCClient{conn: conn, client: objstorepb.NewObjectStoreClient(conn)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			c := open(t, &requests)
			policies, err := c.GetPolicies(context.Background())
			if err != nil || len(policies) != 2 {
				t.Fatalf("GetPolicies = %v, %v; want two policies", policies, err)
			}
			for _, policy := range policies {
				tagged := policy.ID == "tagged"
				policy.ID += "-copy"
				var want error
				if tagged {
					want = common.ErrProviderOnlyPolicy
				}
				if err := c.AddPolicy(context.Background(), policy); !errors.Is(err, want) {
					t.Errorf("AddPolicy of %s = %v, want %v", policy.ID, err, want)
				}
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("%d requests sent, want one", got)
			}
		})
	}
}

// TestLifecyclePolicyToProto_ProviderOnly: the mark is part of the message.
func TestLifecyclePolicyToProto_ProviderOnly(t *testing.T) {
	policy := common.LifecyclePolicy{ID: "p"}
	if lifecyclePolicyToProto(&policy).ProviderOnly {
		t.Error("a plain policy is marked in the message")
	}
	providerrule.Mark(&policy)
	if !lifecyclePolicyToProto(&policy).ProviderOnly {
		t.Error("a marked policy is not marked in the message")
	}
}
