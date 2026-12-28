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

package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestPolicyRequests_RefuseBucket: a policy request that names a bucket is
// refused and changes nothing, since the bucket would be dropped and the
// request would act on the default store.
func TestPolicyRequests_RefuseBucket(t *testing.T) {
	storage := memory.New()
	h := newTestHandler(t, storage)
	handler := gin.New()
	handler.POST("/policies", h.AddPolicy)
	handler.GET("/policies", h.GetPolicies)
	handler.DELETE("/policies/:id", h.RemovePolicy)
	handler.POST("/policies/apply", h.ApplyPolicies)
	if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Nanosecond, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := storage.PutWithContext(context.Background(), "a/1", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	const add = `{"id":"new","prefix":"","retention_seconds":60,"action":"delete"`
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/policies", add + `,"bucket":"photos"}`},
		{http.MethodPost, "/policies", add + `,"bucket":7}`},
		{http.MethodPost, "/policies?bucket=photos", add + `}`},
		{http.MethodGet, "/policies?bucket=photos", ""},
		{http.MethodDelete, "/policies/p?bucket=photos", ""},
		{http.MethodDelete, "/policies/p", `{"bucket":"photos"}`},
		{http.MethodPost, "/policies/apply?bucket=photos", ""},
		{http.MethodPost, "/policies/apply", `{"bucket":"photos"}`},
		{http.MethodPost, "/policies?bucket=&bucket=photos", add + `}`},
		{http.MethodGet, "/policies?bucket=&bucket=photos", ""},
		{http.MethodDelete, "/policies/p?bucket=&bucket=photos", ""},
		{http.MethodPost, "/policies/apply?bucket=&bucket=photos", ""},
		{http.MethodPost, "/policies/apply", `{"bucket":"photos","bucket":""}`},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bucket") {
			t.Errorf("%s %s %s: status %d, body %s, want 400 naming the bucket", tc.method, tc.path, tc.body, w.Code, w.Body)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
		t.Errorf("policies = %+v, %v, want p alone", got, err)
	}
	if found, err := storage.Exists(context.Background(), "a/1"); err != nil || !found {
		t.Errorf("a/1 exists = %v, %v, want it kept", found, err)
	}

	// An empty name names no bucket.
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/policies", strings.NewReader(add+`,"bucket":""}`)))
	if w.Code != http.StatusCreated {
		t.Errorf("empty bucket: status %d, body %s, want 201", w.Code, w.Body)
	}
}

// TestPolicyRequests_RefuseMalformedQuery: a query that cannot be decoded could
// name a bucket, so the request is refused and changes nothing.
func TestPolicyRequests_RefuseMalformedQuery(t *testing.T) {
	storage := memory.New()
	h := newTestHandler(t, storage)
	handler := gin.New()
	handler.POST("/policies", h.AddPolicy)
	handler.GET("/policies", h.GetPolicies)
	handler.DELETE("/policies/:id", h.RemovePolicy)
	handler.POST("/policies/apply", h.ApplyPolicies)
	if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Nanosecond, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := storage.PutWithContext(context.Background(), "a/1", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/policies", `{"id":"new","prefix":"","retention_seconds":60,"action":"delete"}`},
		{http.MethodGet, "/policies", ""},
		{http.MethodDelete, "/policies/p", ""},
		{http.MethodPost, "/policies/apply", ""},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path+"?bucket=%zz", strings.NewReader(tc.body)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "query") {
			t.Errorf("%s %s: status %d, body %s, want 400 naming the query", tc.method, tc.path, w.Code, w.Body)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
		t.Errorf("policies = %+v, %v, want p alone", got, err)
	}
	if found, err := storage.Exists(context.Background(), "a/1"); err != nil || !found {
		t.Errorf("a/1 exists = %v, %v, want it kept", found, err)
	}
}
