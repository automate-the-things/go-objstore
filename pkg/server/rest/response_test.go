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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func TestRespondWithError(t *testing.T) {
	tests := []struct {
		name     string
		code     int
		message  string
		wantCode int
		wantErr  string
	}{
		{
			name:     "bad request error",
			code:     http.StatusBadRequest,
			message:  "invalid input",
			wantCode: http.StatusBadRequest,
			wantErr:  "Bad Request",
		},
		{
			name:     "not found error",
			code:     http.StatusNotFound,
			message:  "object not found",
			wantCode: http.StatusNotFound,
			wantErr:  "Not Found",
		},
		{
			name:     "internal server error",
			code:     http.StatusInternalServerError,
			message:  "something went wrong",
			wantCode: http.StatusInternalServerError,
			wantErr:  "Internal Server Error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			RespondWithError(c, tt.code, tt.message)

			if w.Code != tt.wantCode {
				t.Errorf("RespondWithError() status = %v, want %v", w.Code, tt.wantCode)
			}

			if !contains(w.Body.String(), tt.wantErr) {
				t.Errorf("RespondWithError() body = %v, want to contain %v", w.Body.String(), tt.wantErr)
			}

			if !contains(w.Body.String(), tt.message) {
				t.Errorf("RespondWithError() body = %v, want to contain %v", w.Body.String(), tt.message)
			}
		})
	}
}

func TestRespondWithSuccess(t *testing.T) {
	tests := []struct {
		name     string
		code     int
		message  string
		data     any
		wantCode int
	}{
		{
			name:     "success with data",
			code:     http.StatusOK,
			message:  "operation successful",
			data:     map[string]string{"key": "value"},
			wantCode: http.StatusOK,
		},
		{
			name:     "success without data",
			code:     http.StatusCreated,
			message:  "resource created",
			data:     nil,
			wantCode: http.StatusCreated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			RespondWithSuccess(c, tt.code, tt.message, tt.data)

			if w.Code != tt.wantCode {
				t.Errorf("RespondWithSuccess() status = %v, want %v", w.Code, tt.wantCode)
			}

			if !contains(w.Body.String(), tt.message) {
				t.Errorf("RespondWithSuccess() body = %v, want to contain %v", w.Body.String(), tt.message)
			}
		})
	}
}

func TestRespondWithObject(t *testing.T) {
	now := time.Now()
	metadata := &common.Metadata{
		Size:         1024,
		ETag:         "abc123",
		LastModified: now,
		Custom: map[string]string{
			"author": "test",
		},
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	RespondWithObject(c, "test/key", metadata)

	if w.Code != http.StatusOK {
		t.Errorf("RespondWithObject() status = %v, want %v", w.Code, http.StatusOK)
	}

	body := w.Body.String()
	if !contains(body, "test/key") {
		t.Errorf("RespondWithObject() body should contain key")
	}
	if !contains(body, "1024") {
		t.Errorf("RespondWithObject() body should contain size")
	}
	if !contains(body, "abc123") {
		t.Errorf("RespondWithObject() body should contain etag")
	}
}

func TestRespondWithListObjects(t *testing.T) {
	result := &common.ListResult{
		Objects: []*common.ObjectInfo{
			{
				Key: "obj1",
				Metadata: &common.Metadata{
					Size: 100,
					ETag: "etag1",
				},
			},
			{
				Key: "obj2",
				Metadata: &common.Metadata{
					Size: 200,
					ETag: "etag2",
				},
			},
		},
		CommonPrefixes: []string{"prefix1/", "prefix2/"},
		NextToken:      "token123",
		Truncated:      true,
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	RespondWithListObjects(c, result)

	if w.Code != http.StatusOK {
		t.Errorf("RespondWithListObjects() status = %v, want %v", w.Code, http.StatusOK)
	}

	body := w.Body.String()
	if !contains(body, "obj1") {
		t.Errorf("RespondWithListObjects() body should contain obj1")
	}
	if !contains(body, "obj2") {
		t.Errorf("RespondWithListObjects() body should contain obj2")
	}
	if !contains(body, "token123") {
		t.Errorf("RespondWithListObjects() body should contain token")
	}
	if !contains(body, "true") {
		t.Errorf("RespondWithListObjects() body should contain truncated flag")
	}
}

// TestRespondWithListObjects_NilMetadata checks that an object whose metadata
// is unknown is listed by its key, without the metadata fields.
func TestRespondWithListObjects_NilMetadata(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	RespondWithListObjects(c, &common.ListResult{Objects: []*common.ObjectInfo{{Key: "obj1"}}})

	if w.Code != http.StatusOK {
		t.Errorf("status = %v, want %v", w.Code, http.StatusOK)
	}
	if want := `{"key":"obj1","size":0}`; !contains(w.Body.String(), want) {
		t.Errorf("body = %s, want it to contain %s", w.Body.String(), want)
	}
}

func TestRespondWithListObjectsEmpty(t *testing.T) {
	result := &common.ListResult{
		Objects:        []*common.ObjectInfo{},
		CommonPrefixes: []string{},
		NextToken:      "",
		Truncated:      false,
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	RespondWithListObjects(c, result)

	if w.Code != http.StatusOK {
		t.Errorf("RespondWithListObjects() status = %v, want %v", w.Code, http.StatusOK)
	}

	body := w.Body.String()
	if !contains(body, "[]") {
		t.Errorf("RespondWithListObjects() body should contain empty array")
	}
}

// Helper function
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		findSubstring(s, substr))
}

func findSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// taggedRuleStore lists the policy with the ID tagged as that of a provider rule
// with a tag filter, which the policy does not state.
type taggedRuleStore struct{ common.Storage }

func (s taggedRuleStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	policies, err := s.Storage.GetPolicies()
	for i := range policies {
		if policies[i].ID == "tagged" {
			providerrule.Mark(&policies[i])
		}
	}
	return policies, err
}

// newTaggedRuleStore holds the policies tagged and plain.
func newTaggedRuleStore(t *testing.T) common.Storage {
	t.Helper()
	store := taggedRuleStore{memory.New()}
	for _, id := range []string{"tagged", "plain"} {
		if err := store.AddPolicy(common.LifecyclePolicy{ID: id, Prefix: id + "/", Retention: time.Hour, Action: "delete"}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// TestPolicyRoundTrip_ProviderOnly: a listed policy that does not state its rule
// in full is marked, and adding it under another ID is refused. A plain policy
// is not marked and can be added again.
func TestPolicyRoundTrip_ProviderOnly(t *testing.T) {
	store := newTaggedRuleStore(t)
	h := newTestHandler(t, store)
	router := gin.New()
	router.GET("/policies", h.GetPolicies)
	router.POST("/policies", h.AddPolicy)
	send := func(method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/policies", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	var listed struct {
		Policies []map[string]any `json:"policies"`
	}
	if err := json.Unmarshal(send(http.MethodGet, "").Body.Bytes(), &listed); err != nil || len(listed.Policies) != 2 {
		t.Fatalf("listing = %v, %v, want two policies", listed, err)
	}
	for _, policy := range listed.Policies {
		want := http.StatusCreated
		mark, marked := policy["provider_only"]
		if policy["id"] == "tagged" {
			want = http.StatusBadRequest
			if mark != true {
				t.Errorf("tagged: provider_only = %v, want true", mark)
			}
		} else if marked {
			t.Errorf("%s: provider_only = %v, want none", policy["id"], mark)
		}
		policy["id"] = fmt.Sprint(policy["id"], "-copy")
		body, err := json.Marshal(policy)
		if err != nil {
			t.Fatal(err)
		}
		w := send(http.MethodPost, string(body))
		if w.Code != want {
			t.Errorf("adding %s: status %d, body %s, want %d", body, w.Code, w.Body, want)
		}
		if refused := strings.Contains(w.Body.String(), common.ErrProviderOnlyPolicy.Error()); refused != (want == http.StatusBadRequest) {
			t.Errorf("adding %s: body %s, names ErrProviderOnlyPolicy: %v", body, w.Body, refused)
		}
	}
	if got, err := store.GetPolicies(); err != nil || len(got) != 3 {
		t.Errorf("policies = %+v, %v, want tagged, plain and plain-copy", got, err)
	}
}
