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

package quic

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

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
	initTestFacade(t, store)
	handler, err := NewHandler("", 1<<20, time.Minute, time.Minute, adapters.NewNoOpLogger(), adapters.NewNoOpAuthenticator(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/policies", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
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
