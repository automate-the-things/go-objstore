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
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	restserver "github.com/jeremyhahn/go-objstore/pkg/server/rest"
)

// newPolicyStore returns a memory backend that the real server handlers use.
func newPolicyStore(t *testing.T) common.Storage {
	t.Helper()
	store := memory.New()
	if err := store.Configure(map[string]string{}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	objstore.Reset()
	t.Cleanup(objstore.Reset)
	if err := objstore.Initialize(&objstore.FacadeConfig{
		Backends:       map[string]common.Storage{"default": store},
		DefaultBackend: "default",
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return store
}

// newPolicyRESTClient returns a REST client talking to the real REST handler
// over a memory backend, and that backend.
func newPolicyRESTClient(t *testing.T) (*RESTClient, common.Storage) {
	t.Helper()
	store := newPolicyStore(t)
	handler, err := restserver.NewHandler("")
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	restserver.SetupRoutes(router, handler)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	c, err := NewRESTClient(&Config{ServerURL: server.URL})
	if err != nil {
		t.Fatalf("NewRESTClient: %v", err)
	}
	return c, store
}

// TestRESTClient_AddPolicy_RetentionRoundTrip adds a policy through the client
// and the real handler and reads it back from the store: the retention is the
// one the caller gave, not 0 (#224).
func TestRESTClient_AddPolicy_RetentionRoundTrip(t *testing.T) {
	c, store := newPolicyRESTClient(t)
	want := common.LifecyclePolicy{ID: "p1", Prefix: "logs/", Retention: 720 * time.Hour, Action: "delete"}
	if err := c.AddPolicy(context.Background(), want); err != nil {
		t.Fatalf("AddPolicy: %v", err)
	}
	got, err := store.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("stored policies = %+v, want [%+v]", got, want)
	}
	listed, err := c.GetPolicies(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0] != want {
		t.Fatalf("listed policies = %+v, want [%+v]", listed, want)
	}
}

// TestRESTClient_AddPolicy_RefusedRetention checks that a retention no store
// takes comes back as an error and stores nothing.
func TestRESTClient_AddPolicy_RefusedRetention(t *testing.T) {
	c, store := newPolicyRESTClient(t)
	for _, retention := range []time.Duration{0, -time.Hour} {
		err := c.AddPolicy(context.Background(), common.LifecyclePolicy{ID: "p1", Retention: retention, Action: "delete"})
		if err == nil {
			t.Errorf("AddPolicy with retention %v: want an error", retention)
		}
	}
	got, err := store.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("stored policies = %+v, want none", got)
	}
}
