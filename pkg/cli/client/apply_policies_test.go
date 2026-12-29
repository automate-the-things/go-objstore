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
	"net/http/httptest"
	"strings"
	"testing"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
)

const failedActionsText = "policies applied with errors, failed actions: 2"

// failedPoliciesServer answers a run of the policies in which two actions failed.
type failedPoliciesServer struct{ mockGRPCServer }

func (*failedPoliciesServer) ApplyPolicies(context.Context, *objstorepb.ApplyPoliciesRequest) (*objstorepb.ApplyPoliciesResponse, error) {
	return &objstorepb.ApplyPoliciesResponse{PoliciesCount: 1, ObjectsProcessed: 3, Message: "lifecycle " + failedActionsText}, nil
}

// A run in which actions failed is an error of the client, with the counts that
// the server sent.
func TestApplyPoliciesReturnsFailedActions(t *testing.T) {
	answer := func(message string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"message":"` + message + `","policies_count":1,"objects_processed":3}`))
		})
	}
	for name, connect := range map[string]func(*testing.T) Client{
		"grpc": func(t *testing.T) Client {
			conn := serveGRPC(t, &failedPoliciesServer{})
			t.Cleanup(func() { _ = conn.Close() })
			return &GRPCClient{conn: conn, client: objstorepb.NewObjectStoreClient(conn)}
		},
		"rest": func(t *testing.T) Client {
			server := httptest.NewServer(answer("Lifecycle " + failedActionsText))
			t.Cleanup(server.Close)
			c, err := NewRESTClient(&Config{ServerURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			return c
		},
		"quic": func(t *testing.T) Client {
			server := newHTTP3TestServer(t, answer("lifecycle "+failedActionsText))
			t.Cleanup(func() { server.Close() })
			return newQUICTestClient(t, server.URL)
		},
	} {
		t.Run(name, func(t *testing.T) {
			count, processed, err := connect(t).ApplyPolicies(t.Context())
			if !errors.Is(err, ErrServerError) || !strings.Contains(err.Error(), failedActionsText) {
				t.Errorf("error = %v, want one that names the failed actions", err)
			}
			if count != 1 || processed != 3 {
				t.Errorf("counts = %d and %d, want 1 and 3", count, processed)
			}
		})
	}
}
