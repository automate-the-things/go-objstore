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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// newPolicyRouter serves the policy calls of a memory store behind the size limit.
func newPolicyRouter(t *testing.T, limit int64) (*gin.Engine, common.Storage) {
	t.Helper()
	storage := memory.New()
	h := newTestHandler(t, storage)
	router := gin.New()
	router.Use(RequestSizeLimitMiddleware(limit))
	router.GET("/policies", h.GetPolicies)
	router.POST("/policies", h.AddPolicy)
	router.DELETE("/policies/:id", h.RemovePolicy)
	router.POST("/policies/apply", h.ApplyPolicies)
	return router, storage
}

// TestPolicyRequests_RefuseBadBody: a policy request whose body is malformed or
// over the limit of the server is refused and changes nothing.
func TestPolicyRequests_RefuseBadBody(t *testing.T) {
	const limit = 256
	const add = `{"id":"new","prefix":"","retention_seconds":60,"action":"delete"}`
	padding := strings.Repeat(" ", limit)
	broken := func() io.Reader {
		return io.MultiReader(strings.NewReader("{}"), iotest.ErrReader(errors.New("stream reset")))
	}
	// A body that is no strings.Reader has no Content-Length.
	chunked := func(body string) io.Reader { return io.MultiReader(strings.NewReader(body)) }
	for _, route := range []struct{ method, path, valid string }{
		{http.MethodPost, "/policies", add},
		{http.MethodDelete, "/policies/p", "{}"},
		{http.MethodPost, "/policies/apply", "{}"},
	} {
		for _, tc := range []struct {
			name string
			body io.Reader
			want int
		}{
			{"cut off", strings.NewReader(`{"bucket":`), http.StatusBadRequest},
			{"no JSON", strings.NewReader("bucket=photos"), http.StatusBadRequest},
			{"null", strings.NewReader("null"), http.StatusBadRequest},
			{"array", strings.NewReader(`[{"bucket":"photos"}]`), http.StatusBadRequest},
			{"second value", strings.NewReader(route.valid + `{"bucket":"photos"}`), http.StatusBadRequest},
			{"read error", broken(), http.StatusBadRequest},
			{"too large", strings.NewReader(route.valid + padding), http.StatusRequestEntityTooLarge},
			{"too large without a length", chunked(route.valid + padding), http.StatusRequestEntityTooLarge},
		} {
			t.Run(route.method+" "+route.path+" "+tc.name, func(t *testing.T) {
				handler, storage := newPolicyRouter(t, limit)
				if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Nanosecond, Action: "delete"}); err != nil {
					t.Fatal(err)
				}
				if err := storage.PutWithContext(context.Background(), "a/1", strings.NewReader("x")); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Millisecond)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(route.method, route.path, tc.body))
				if w.Code != tc.want {
					t.Errorf("status %d, body %s, want %d", w.Code, w.Body, tc.want)
				}
				if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
					t.Errorf("policies = %+v, %v, want p alone", got, err)
				}
				if found, err := storage.Exists(context.Background(), "a/1"); err != nil || !found {
					t.Errorf("a/1 exists = %v, %v, want it kept", found, err)
				}
			})
		}
	}
}

// TestPolicyRequests_AcceptBody: apply and remove act without a body and with an
// object that names no bucket, up to the limit of the server.
func TestPolicyRequests_AcceptBody(t *testing.T) {
	const limit = 64
	handler, storage := newPolicyRouter(t, limit)
	for _, body := range []string{"", "\n", "{}", `{"bucket":null}`, "{}" + strings.Repeat(" ", limit-2)} {
		if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Hour, Action: "delete"}); err != nil {
			t.Fatal(err)
		}
		for _, route := range []struct{ method, path string }{
			{http.MethodPost, "/policies/apply"},
			{http.MethodDelete, "/policies/p"},
		} {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(route.method, route.path, strings.NewReader(body)))
			if w.Code != http.StatusOK {
				t.Errorf("%s %s with body %q: status %d, body %s, want 200", route.method, route.path, body, w.Code, w.Body)
			}
		}
	}
}

// TestPolicyRequests_ListBody: a list request obeys the body rules of the other
// policy calls, also on a server whose own limit is above 1 MiB.
func TestPolicyRequests_ListBody(t *testing.T) {
	const largest = 1 << 20
	handler, storage := newPolicyRouter(t, 2*largest)
	if err := storage.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	full := "{}" + strings.Repeat(" ", largest-2)
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"empty", "", http.StatusOK},
		{"empty object", "{}", http.StatusOK},
		{"1 MiB", full, http.StatusOK},
		{"over 1 MiB", full + " ", http.StatusRequestEntityTooLarge},
		{"bucket", `{"bucket":"photos"}`, http.StatusBadRequest},
		{"no JSON", "bucket=photos", http.StatusBadRequest},
	} {
		for _, length := range []struct {
			name string
			body io.Reader
		}{
			{"with a length", strings.NewReader(tc.body)},
			// A body that is no strings.Reader has no Content-Length.
			{"without a length", io.MultiReader(strings.NewReader(tc.body))},
		} {
			t.Run(tc.name+" "+length.name, func(t *testing.T) {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/policies", length.body))
				if w.Code != tc.want {
					t.Errorf("status %d, body %s, want %d", w.Code, w.Body, tc.want)
				}
				if listed := strings.Contains(w.Body.String(), `"id":"p"`); listed != (tc.want == http.StatusOK) {
					t.Errorf("status %d, body %s: policy p listed = %v", w.Code, w.Body, listed)
				}
			})
		}
	}
}

// TestPolicyRequests_BodyLimitWithoutMiddleware: handlers mounted without the
// size limit of the server still refuse a policy body that is too large.
func TestPolicyRequests_BodyLimitWithoutMiddleware(t *testing.T) {
	h := newTestHandler(t, memory.New())
	handler := gin.New()
	handler.DELETE("/policies/:id", h.RemovePolicy)
	handler.POST("/policies/apply", h.ApplyPolicies)
	body := "{}" + strings.Repeat(" ", 1<<20)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/policies/apply"},
		{http.MethodDelete, "/policies/p"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(route.method, route.path, strings.NewReader(body)))
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s: status %d, body %s, want 413", route.method, route.path, w.Code, w.Body)
		}
	}
}
