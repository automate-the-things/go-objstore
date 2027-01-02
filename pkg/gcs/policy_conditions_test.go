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

//go:build gcpstorage

package gcs

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

// ruleServer answers as the JSON API does for the metadata of one bucket.
type ruleServer struct {
	mu             sync.Mutex
	metageneration int64
	prefixes       []string // of the delete rules
	afterRead      func()   // called with mu held after an answer was made
}

// ruleDocument is the part of a bucket resource the server knows.
type ruleDocument struct {
	Name           string `json:"name"`
	Metageneration int64  `json:"metageneration,string"`
	Lifecycle      struct {
		Rule []ruleEntry `json:"rule"`
	} `json:"lifecycle"`
}

type ruleEntry struct {
	Action struct {
		Type string `json:"type"`
	} `json:"action"`
	Condition struct {
		Age           int64    `json:"age"`
		MatchesPrefix []string `json:"matchesPrefix"`
	} `json:"condition"`
}

func (s *ruleServer) document() ruleDocument {
	doc := ruleDocument{Name: "b", Metageneration: s.metageneration}
	for _, prefix := range s.prefixes {
		var rule ruleEntry
		rule.Action.Type = storage.DeleteAction
		rule.Condition.Age = 7
		rule.Condition.MatchesPrefix = []string{prefix}
		doc.Lifecycle.Rule = append(doc.Lifecycle.Rule, rule)
	}
	return doc
}

func (s *ruleServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodPatch {
		if match := r.URL.Query().Get("ifMetagenerationMatch"); match != "" && match != strconv.FormatInt(s.metageneration, 10) {
			http.Error(w, "conditionNotMet", http.StatusPreconditionFailed)
			return
		}
		var doc ruleDocument
		if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.metageneration++
		s.prefixes = nil
		for i := range doc.Lifecycle.Rule {
			s.prefixes = append(s.prefixes, doc.Lifecycle.Rule[i].Condition.MatchesPrefix...)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(s.document()); err != nil {
		return // the client went away
	}
	if r.Method == http.MethodGet && s.afterRead != nil {
		s.afterRead()
	}
}

// TestGCS_PolicyEditKeepsOtherEdit: AddPolicy and RemovePolicy write the rules
// only over those they read. A rule another client added in between stays, and
// the call returns a conflict.
func TestGCS_PolicyEditKeepsOtherEdit(t *testing.T) {
	added := common.LifecyclePolicy{ID: "new", Prefix: "new/", Retention: 7 * 24 * time.Hour, Action: "delete"}
	for _, tc := range []struct {
		name  string
		edit  func(g *GCS) error
		alone []string // the rules after the edit without another client
	}{
		{"add", func(g *GCS) error { return g.AddPolicy(added) }, []string{"logs/", "tmp/", "new/"}},
		{"remove", func(g *GCS) error { return g.RemovePolicy("rule-0") }, []string{"tmp/"}},
	} {
		for _, concurrent := range []bool{false, true} {
			t.Run(tc.name+" concurrent "+strconv.FormatBool(concurrent), func(t *testing.T) {
				rules := &ruleServer{metageneration: 3, prefixes: []string{"logs/", "tmp/"}}
				want := tc.alone
				if concurrent {
					want = []string{"logs/", "tmp/", "other/"}
					rules.afterRead = func() {
						rules.metageneration++
						rules.prefixes = append(rules.prefixes, "other/")
					}
				}
				srv := httptest.NewServer(rules)
				defer srv.Close()
				client, err := storage.NewClient(t.Context(),
					option.WithEndpoint(srv.URL+"/storage/v1/"), option.WithoutAuthentication())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = client.Close() }()

				err = tc.edit(&GCS{bucket: "b", client: clientWrapper{client}})
				if concurrent != errors.Is(err, common.ErrObjectChanged) || !concurrent && err != nil {
					t.Errorf("error = %v, want a conflict: %v", err, concurrent)
				}
				rules.mu.Lock()
				defer rules.mu.Unlock()
				if !slices.Equal(rules.prefixes, want) {
					t.Errorf("rules = %q, want %q", rules.prefixes, want)
				}
			})
		}
	}
}

// TestGCS_GetPolicies_ConditionsStayWithProvider: every delete rule is
// returned, but only one that a single prefix and an age state in full may be
// applied by a manual pass.
func TestGCS_GetPolicies_ConditionsStayWithProvider(t *testing.T) {
	prefix := []string{"logs/"}
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		cond        storage.LifecycleCondition
		enforceable bool
	}{
		{"prefix and age", storage.LifecycleCondition{AgeInDays: 7, MatchesPrefix: prefix}, true},
		{"age only", storage.LifecycleCondition{AgeInDays: 7}, true},
		{"no age", storage.LifecycleCondition{MatchesPrefix: prefix}, false},
		{"all objects", storage.LifecycleCondition{AllObjects: true}, false},
		{"more prefixes", storage.LifecycleCondition{AgeInDays: 7, MatchesPrefix: []string{"logs/", "tmp/"}}, false},
		{"suffix", storage.LifecycleCondition{AgeInDays: 7, MatchesPrefix: prefix, MatchesSuffix: []string{".tmp"}}, false},
		{"storage class", storage.LifecycleCondition{AgeInDays: 7, MatchesStorageClasses: []string{"NEARLINE"}}, false},
		{"created before", storage.LifecycleCondition{AgeInDays: 7, CreatedBefore: day}, false},
		{"live", storage.LifecycleCondition{AgeInDays: 7, Liveness: storage.Live}, false},
		{"archived", storage.LifecycleCondition{AgeInDays: 7, Liveness: storage.Archived}, false},
		{"newer versions", storage.LifecycleCondition{AgeInDays: 7, NumNewerVersions: 3}, false},
		{"custom time before", storage.LifecycleCondition{AgeInDays: 7, CustomTimeBefore: day}, false},
		{"days since custom time", storage.LifecycleCondition{AgeInDays: 7, DaysSinceCustomTime: 1}, false},
		{"days since noncurrent", storage.LifecycleCondition{AgeInDays: 7, DaysSinceNoncurrentTime: 1}, false},
		{"noncurrent before", storage.LifecycleCondition{AgeInDays: 7, NoncurrentTimeBefore: day}, false},
		{"more days than a duration holds", storage.LifecycleCondition{AgeInDays: math.MaxInt32}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: &storage.BucketAttrs{
				Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{{
					Action:    storage.LifecycleAction{Type: storage.DeleteAction},
					Condition: tt.cond,
				}}},
			}}}}
			policies, err := g.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if len(policies) != 1 {
				t.Fatalf("policies = %+v, want the rule listed", policies)
			}
			held, providerOnly, err := g.lifecycleRules()
			if err != nil {
				t.Fatal(err)
			}
			if got := len(common.EnforceablePolicies(context.Background(), held)) == 1 && len(providerOnly) == 0; got != tt.enforceable {
				t.Errorf("enforceable = %v, want %v: %+v", got, tt.enforceable, policies)
			}
		})
	}
}
