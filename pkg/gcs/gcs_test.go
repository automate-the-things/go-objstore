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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	raw "google.golang.org/api/storage/v1"
)

// Test error variables
var (
	errReadError            = errors.New("read error")
	errDelErr               = errors.New("del err")
	errAttrsError           = errors.New("attrs error")
	errObjectNotExist       = storage.ErrObjectNotExist
	errCloseError           = errors.New("close error")
	errWriteError           = errors.New("write error")
	errClientCreationFailed = errors.New("client creation failed")
	errPutFailed            = errors.New("put failed")
)

func TestGCS_AddPolicy_Success(t *testing.T) {
	mockBucket := &mockGCSBucket{
		objects: make(map[string][]byte),
	}
	g := &GCS{
		client: &mockGCSClient{bucket: mockBucket},
		bucket: "test-bucket",
	}

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * 7 * time.Hour,
		Action:    "delete",
	}
	err := g.AddPolicy(policy)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Verify the bucket lifecycle was configured correctly
	attrs, err := mockBucket.Attrs(context.Background())
	if err != nil {
		t.Fatalf("expected no error getting bucket attrs, got %v", err)
	}
	if len(attrs.Lifecycle.Rules) != 1 {
		t.Fatalf("expected 1 lifecycle rule, got %d", len(attrs.Lifecycle.Rules))
	}

	rule := attrs.Lifecycle.Rules[0]

	// Verify condition prefix
	if rule.Condition.MatchesPrefix == nil || len(rule.Condition.MatchesPrefix) != 1 {
		t.Fatal("expected 1 prefix in condition")
	}
	if rule.Condition.MatchesPrefix[0] != "logs/" {
		t.Fatalf("expected prefix 'logs/', got %s", rule.Condition.MatchesPrefix[0])
	}

	// Verify age is set correctly (7 days)
	if rule.Condition.AgeInDays != 7 {
		t.Fatalf("expected age 7 days, got %d", rule.Condition.AgeInDays)
	}

	// Verify delete action
	if rule.Action.Type != "Delete" {
		t.Fatalf("expected action type 'Delete', got %s", rule.Action.Type)
	}

	// Verify no storage class change for delete action
	if rule.Action.StorageClass != "" {
		t.Fatalf("expected no storage class for delete action, got %s", rule.Action.StorageClass)
	}

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(policies))
	}
	// Note: GCS generates IDs as "rule-0", "rule-1", etc.
	if policies[0].Prefix != "logs/" {
		t.Fatalf("expected logs/ prefix, got %s", policies[0].Prefix)
	}
}

func TestGCS_AddPolicy_Archive(t *testing.T) {
	mockBucket := &mockGCSBucket{
		objects: make(map[string][]byte),
	}
	g := &GCS{
		client: &mockGCSClient{bucket: mockBucket},
		bucket: "test-bucket",
	}

	policy := common.LifecyclePolicy{
		ID:        "archive-policy",
		Prefix:    "old-data/",
		Retention: 30 * 24 * time.Hour,
		Action:    "archive",
	}
	err := g.AddPolicy(policy)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Verify the bucket lifecycle was configured correctly
	attrs, err := mockBucket.Attrs(context.Background())
	if err != nil {
		t.Fatalf("expected no error getting bucket attrs, got %v", err)
	}
	if len(attrs.Lifecycle.Rules) != 1 {
		t.Fatalf("expected 1 lifecycle rule, got %d", len(attrs.Lifecycle.Rules))
	}

	rule := attrs.Lifecycle.Rules[0]

	// Verify condition prefix
	if rule.Condition.MatchesPrefix == nil || len(rule.Condition.MatchesPrefix) != 1 {
		t.Fatal("expected 1 prefix in condition")
	}
	if rule.Condition.MatchesPrefix[0] != "old-data/" {
		t.Fatalf("expected prefix 'old-data/', got %s", rule.Condition.MatchesPrefix[0])
	}

	// Verify age is set correctly (30 days)
	if rule.Condition.AgeInDays != 30 {
		t.Fatalf("expected age 30 days, got %d", rule.Condition.AgeInDays)
	}

	// Verify SetStorageClass action
	if rule.Action.Type != "SetStorageClass" {
		t.Fatalf("expected action type 'SetStorageClass', got %s", rule.Action.Type)
	}

	// Verify storage class is ARCHIVE
	if rule.Action.StorageClass != "ARCHIVE" {
		t.Fatalf("expected storage class 'ARCHIVE', got %s", rule.Action.StorageClass)
	}

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(policies))
	}
	if policies[0].Prefix != "old-data/" {
		t.Fatalf("expected old-data/ prefix, got %s", policies[0].Prefix)
	}
	if policies[0].Action != "archive" {
		t.Fatalf("expected action 'archive', got %s", policies[0].Action)
	}
}

// A policy added again with another action replaces its rule. GCS counts whole
// days, so the retention is rounded up in the rule and in the search for it. A
// rounded retention can meet the rule of another policy, so it replaces no rule
// of the other action and the bucket stays as it is.
func TestGCS_AddPolicy_ReplacesAction(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retention time.Duration
		days      int64
		refused   bool
	}{
		{"no retention", 0, 1, true},
		{"60 seconds", 60 * time.Second, 1, true},
		{"just below a day", 24*time.Hour - time.Second, 1, true},
		{"one day", 24 * time.Hour, 1, false},
		{"just above a day", 24*time.Hour + time.Nanosecond, 2, true},
		{"a day and a half", 36 * time.Hour, 2, true},
		{"seven days", 7 * 24 * time.Hour, 7, false},
		{"the longest duration", math.MaxInt64, 106752, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockBucket := &mockGCSBucket{objects: make(map[string][]byte)}
			g := &GCS{client: &mockGCSClient{bucket: mockBucket}, bucket: "test-bucket"}
			policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: tc.retention, Action: "delete"}
			other := common.LifecyclePolicy{ID: "o", Prefix: "other/", Retention: tc.retention, Action: "delete"}
			archive := policy
			archive.Action = "archive"
			for _, p := range []common.LifecyclePolicy{other, policy, policy} {
				if err := g.AddPolicy(p); err != nil {
					t.Fatal(err)
				}
			}
			action := "SetStorageClass"
			err := g.AddPolicy(archive)
			if tc.refused {
				action = "Delete"
				if !errors.Is(err, common.ErrAlreadyExists) || !strings.Contains(err.Error(), "rule-1") {
					t.Errorf("AddPolicy = %v, want an ErrAlreadyExists that names rule-1", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}

			attrs, err := mockBucket.Attrs(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for i := range attrs.Lifecycle.Rules {
				rule := &attrs.Lifecycle.Rules[i]
				if rule.Condition.AgeInDays != tc.days {
					t.Errorf("rule for %v has age %d, want %d", rule.Condition.MatchesPrefix, rule.Condition.AgeInDays, tc.days)
				}
				prefix := rule.Condition.MatchesPrefix[0]
				got[prefix] = append(got[prefix], rule.Action.Type)
			}
			policies, err := g.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range policies {
				if p.Retention < tc.retention {
					t.Errorf("GetPolicies reports %v for %s, which is less than %v", p.Retention, p.Prefix, tc.retention)
				}
			}
			want := map[string][]string{"logs/": {action}, "other/": {"Delete"}}
			if !maps.EqualFunc(got, want, slices.Equal) {
				t.Errorf("actions of the rules by prefix = %v, want %v", got, want)
			}
		})
	}
}

// GetPolicies names a policy by the index of its rule, so an update changes the
// rule where it is and the ID of each other rule stays.
func TestGCS_AddPolicy_KeepsIDsOfRules(t *testing.T) {
	logs := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete"}
	other := common.LifecyclePolicy{ID: "o", Prefix: "other/", Retention: 24 * time.Hour, Action: "delete"}
	archive := logs
	archive.Action = "archive"
	duplicate := storage.LifecycleRule{
		Action:    storage.LifecycleAction{Type: storage.DeleteAction},
		Condition: storage.LifecycleCondition{AgeInDays: 1, MatchesPrefix: []string{"logs/"}},
	}
	for name, tc := range map[string]struct {
		rules []storage.LifecycleRule
		want  map[string]string
	}{
		"one rule":   {nil, map[string]string{"rule-0": "logs/ archive", "rule-1": "other/ delete"}},
		"duplicates": {[]storage.LifecycleRule{duplicate, duplicate}, map[string]string{"rule-0": "logs/ archive", "rule-1": "logs/ archive", "rule-2": "other/ delete"}},
	} {
		t.Run(name, func(t *testing.T) {
			mockBucket := &mockGCSBucket{bucketAttrs: &storage.BucketAttrs{Lifecycle: storage.Lifecycle{Rules: tc.rules}}}
			g := &GCS{client: &mockGCSClient{bucket: mockBucket}, bucket: "test-bucket"}
			for _, p := range []common.LifecyclePolicy{logs, other, archive} {
				if err := g.AddPolicy(p); err != nil {
					t.Fatal(err)
				}
			}
			policies, err := g.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, p := range policies {
				got[p.ID] = p.Prefix + " " + p.Action
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("policies by ID = %v, want %v", got, tc.want)
			}
		})
	}
}

// Earlier versions cut the retention to whole days. A policy whose cut rule is
// still in the bucket is refused, because the old rule would go on acting beside
// the new one. After the removal of the old rule the policy can be added.
func TestGCS_AddPolicy_RefusesRuleOfCutRetention(t *testing.T) {
	remove := storage.LifecycleAction{Type: storage.DeleteAction}
	archive := storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: "ARCHIVE"}
	for _, tc := range []struct {
		name      string
		old       storage.LifecycleAction
		oldDays   int64
		retention time.Duration
		action    string
	}{
		{"delete to archive", remove, 1, 36 * time.Hour, "archive"},
		{"archive to delete", archive, 1, 36 * time.Hour, "delete"},
		{"the same action", remove, 1, 36 * time.Hour, "delete"},
		{"several days", remove, 7, 7*24*time.Hour + time.Second, "archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := []storage.LifecycleRule{
				{Action: remove, Condition: storage.LifecycleCondition{AgeInDays: tc.oldDays, MatchesPrefix: []string{"other/"}}},
				{Action: tc.old, Condition: storage.LifecycleCondition{AgeInDays: tc.oldDays, MatchesPrefix: []string{"logs/"}}},
			}
			mockBucket := &mockGCSBucket{bucketAttrs: &storage.BucketAttrs{
				Lifecycle: storage.Lifecycle{Rules: slices.Clone(old)},
			}}
			g := &GCS{client: &mockGCSClient{bucket: mockBucket}, bucket: "test-bucket"}
			policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: tc.retention, Action: tc.action}

			err := g.AddPolicy(policy)
			if !errors.Is(err, common.ErrAlreadyExists) || !strings.Contains(err.Error(), "rule-1") {
				t.Errorf("AddPolicy = %v, want an ErrAlreadyExists that names rule-1", err)
			}
			if got := mockBucket.bucketAttrs.Lifecycle.Rules; !reflect.DeepEqual(got, old) {
				t.Fatalf("rules after the refusal = %+v, want %+v", got, old)
			}

			if err := g.RemovePolicy("rule-1"); err != nil {
				t.Fatal(err)
			}
			if err := g.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			got := mockBucket.bucketAttrs.Lifecycle.Rules
			if len(got) != 2 || !reflect.DeepEqual(got[0], old[0]) || got[1].Condition.AgeInDays != tc.oldDays+1 {
				t.Errorf("rules after the removal and the add = %+v", got)
			}
		})
	}
}

// foreignRules returns rules for logs/ and one day that AddPolicy does not write.
func foreignRules() map[string]storage.LifecycleRule {
	remove := storage.LifecycleAction{Type: storage.DeleteAction}
	logs := []string{"logs/"}
	return map[string]storage.LifecycleRule{
		"two prefixes": {Action: remove, Condition: storage.LifecycleCondition{
			AgeInDays: 1, MatchesPrefix: []string{"logs/", "reports/"}}},
		"suffix": {Action: remove, Condition: storage.LifecycleCondition{
			AgeInDays: 1, MatchesPrefix: logs, MatchesSuffix: []string{".tmp"}}},
		"storage class": {Action: remove, Condition: storage.LifecycleCondition{
			AgeInDays: 1, MatchesPrefix: logs, MatchesStorageClasses: []string{"NEARLINE"}}},
		"newer versions": {Action: remove, Condition: storage.LifecycleCondition{
			AgeInDays: 1, MatchesPrefix: logs, NumNewerVersions: 3}},
		"noncurrent versions": {Action: remove, Condition: storage.LifecycleCondition{
			AgeInDays: 1, MatchesPrefix: logs, Liveness: storage.Archived}},
		"created before": {Action: remove, Condition: storage.LifecycleCondition{
			AgeInDays: 1, MatchesPrefix: logs, CreatedBefore: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}},
		"unfinished uploads": {
			Action:    storage.LifecycleAction{Type: storage.AbortIncompleteMPUAction},
			Condition: storage.LifecycleCondition{AgeInDays: 1, MatchesPrefix: logs}},
		"other storage class": {
			Action:    storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: "NEARLINE"},
			Condition: storage.LifecycleCondition{AgeInDays: 1, MatchesPrefix: logs}},
	}
}

// A rule that AddPolicy did not write stays when a policy for its first prefix
// and its age is added, replaced and removed.
func TestGCS_Policies_KeepForeignRule(t *testing.T) {
	for name, foreign := range foreignRules() {
		t.Run(name, func(t *testing.T) {
			mockBucket := &mockGCSBucket{bucketAttrs: &storage.BucketAttrs{
				Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{foreign}},
			}}
			g := &GCS{client: &mockGCSClient{bucket: mockBucket}, bucket: "test-bucket"}
			assertRules := func(step string, want ...storage.LifecycleRule) {
				t.Helper()
				if got := mockBucket.bucketAttrs.Lifecycle.Rules; !reflect.DeepEqual(got, want) {
					t.Fatalf("rules after %s = %+v, want %+v", step, got, want)
				}
			}
			written := storage.LifecycleRule{
				Action:    storage.LifecycleAction{Type: storage.DeleteAction},
				Condition: storage.LifecycleCondition{AgeInDays: 1, MatchesPrefix: []string{"logs/"}},
			}
			policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete"}

			if err := g.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			assertRules("the first add", foreign, written)

			policy.Action = "archive"
			if err := g.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			written.Action = storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: "ARCHIVE"}
			assertRules("the second add", foreign, written)

			if err := g.RemovePolicy("rule-1"); err != nil {
				t.Fatal(err)
			}
			assertRules("the removal", foreign)
		})
	}
}

// Removing a rule with several prefixes keeps the policy rule for the first one.
func TestGCS_RemovePolicy_KeepsPolicyOfFirstPrefix(t *testing.T) {
	foreign := foreignRules()["two prefixes"]
	mockBucket := &mockGCSBucket{bucketAttrs: &storage.BucketAttrs{
		Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{foreign}},
	}}
	g := &GCS{client: &mockGCSClient{bucket: mockBucket}, bucket: "test-bucket"}
	policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete"}
	if err := g.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	if err := g.RemovePolicy("rule-0"); err != nil {
		t.Fatal(err)
	}
	rules := mockBucket.bucketAttrs.Lifecycle.Rules
	if len(rules) != 1 || !slices.Equal(rules[0].Condition.MatchesPrefix, []string{"logs/"}) {
		t.Fatalf("rules after the removal = %+v, want the one for logs/ alone", rules)
	}
}

// The removal of a rule that AddPolicy cannot have written removes that rule
// alone, also when another rule has the same condition.
func TestGCS_RemovePolicy_KeepsRuleWithSameCondition(t *testing.T) {
	remove := storage.LifecycleAction{Type: storage.DeleteAction}
	archive := storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: "ARCHIVE"}
	pairs := map[string][2]storage.LifecycleRule{
		"no prefix": {
			{Action: remove, Condition: storage.LifecycleCondition{AgeInDays: 1}},
			{Action: archive, Condition: storage.LifecycleCondition{AgeInDays: 1}},
		},
		"no age": {
			{Action: remove, Condition: storage.LifecycleCondition{MatchesPrefix: []string{"logs/"}}},
			{Action: archive, Condition: storage.LifecycleCondition{MatchesPrefix: []string{"logs/"}}},
		},
	}
	for name, foreign := range foreignRules() {
		other := storage.LifecycleRule{Action: archive, Condition: foreign.Condition}
		pairs[name] = [2]storage.LifecycleRule{foreign, other}
	}
	for name, pair := range pairs {
		t.Run(name, func(t *testing.T) {
			for i, id := range []string{"rule-0", "rule-1"} {
				mockBucket := &mockGCSBucket{bucketAttrs: &storage.BucketAttrs{
					Lifecycle: storage.Lifecycle{Rules: slices.Clone(pair[:])},
				}}
				g := &GCS{client: &mockGCSClient{bucket: mockBucket}, bucket: "test-bucket"}
				if err := g.RemovePolicy(id); err != nil {
					t.Fatal(err)
				}
				want := []storage.LifecycleRule{pair[1-i]}
				if got := mockBucket.bucketAttrs.Lifecycle.Rules; !reflect.DeepEqual(got, want) {
					t.Errorf("rules after the removal of %s = %+v, want %+v", id, got, want)
				}
			}
		})
	}
}

// Two rules for one prefix and age can have different actions. GetPolicies
// gives each its own ID, and the removal of one keeps the other.
func TestGCS_RemovePolicy_KeepsRuleWithOtherAction(t *testing.T) {
	condition := storage.LifecycleCondition{AgeInDays: 1, MatchesPrefix: []string{"logs/"}}
	rules := []storage.LifecycleRule{
		{Action: storage.LifecycleAction{Type: storage.DeleteAction}, Condition: condition},
		{Action: storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: "ARCHIVE"}, Condition: condition},
	}
	for id, kept := range map[string]storage.LifecycleRule{"rule-0": rules[1], "rule-1": rules[0]} {
		mockBucket := &mockGCSBucket{bucketAttrs: &storage.BucketAttrs{
			Lifecycle: storage.Lifecycle{Rules: slices.Clone(rules)},
		}}
		g := &GCS{client: &mockGCSClient{bucket: mockBucket}, bucket: "test-bucket"}
		if err := g.RemovePolicy(id); err != nil {
			t.Fatal(err)
		}
		if left := mockBucket.bucketAttrs.Lifecycle.Rules; !reflect.DeepEqual(left, []storage.LifecycleRule{kept}) {
			t.Errorf("rules after the removal of %s = %+v, want only %+v", id, left, kept)
		}
	}
}

// A delete of a missing object is common.ErrKeyNotFound. Any other error is
// returned as it is.
func TestGCS_Delete_MissingKeyIsErrKeyNotFound(t *testing.T) {
	oldDelete := gcsDeleteFn
	t.Cleanup(func() { gcsDeleteFn = oldDelete })
	missing := fmt.Errorf("%w: %w", storage.ErrObjectNotExist,
		&googleapi.Error{Code: http.StatusNotFound, Message: "No such object: b/logs/missing"})
	g := &GCS{client: clientWrapper{&storage.Client{}}, bucket: "b"}
	for name, remove := range map[string]func(string) error{
		"Delete":            g.Delete,
		"DeleteWithContext": func(key string) error { return g.DeleteWithContext(t.Context(), key) },
	} {
		t.Run(name, func(t *testing.T) {
			gcsDeleteFn = func(*storage.ObjectHandle, context.Context) error { return missing }
			err := remove("logs/missing")
			assertGCSKeyNotFound(t, err)
			if !strings.Contains(err.Error(), "logs/missing") {
				t.Errorf("the error does not name the key: %v", err)
			}

			gcsDeleteFn = func(*storage.ObjectHandle, context.Context) error { return errDelErr }
			if err := remove("logs/missing"); !errors.Is(err, errDelErr) || errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("expected the delete error alone, got %v", err)
			}
		})
	}
}

// The service answers a delete with 404 and the reason notFound for a missing
// object and for a missing bucket. Only a delete of an object that is known to
// be absent from its bucket is common.ErrKeyNotFound: the replication takes that
// for a delete that is done.
func TestGCS_Delete_MissingBucketIsNotErrKeyNotFound(t *testing.T) {
	const noBucket = "The specified bucket does not exist."
	for _, tc := range []struct {
		name, key, message string
		// lookup is the status of a listing of the bucket, or 0 when the message
		// is enough and no listing is expected.
		lookup int
		listed []string // the names in the listing
		// want is nil when the error is neither of the two.
		want error
	}{
		{"missing bucket", "logs/a", noBucket, 0, nil, common.ErrBucketNotFound},
		{"missing object", "logs/a", "No such object: b/logs/a", 0, nil, common.ErrKeyNotFound},
		{"missing object named like the message", noBucket, "No such object: b/" + noBucket, 0, nil, common.ErrKeyNotFound},
		{"unknown message and the object is not listed", "logs/a", "Not Found", http.StatusOK, nil, common.ErrKeyNotFound},
		{"unknown message and a longer name is listed", "logs/a", "Not Found", http.StatusOK, []string{"logs/a/b"}, common.ErrKeyNotFound},
		{"unknown message and the object is listed", "logs/a", "Not Found", http.StatusOK, []string{"logs/a", "logs/a/b"}, nil},
		{"unknown message and no bucket", "logs/a", "Not Found", http.StatusNotFound, nil, common.ErrBucketNotFound},
		{"unknown message and the bucket cannot be listed", "logs/a", "Not Found", http.StatusForbidden, nil, nil},
		{"message about another object", "logs/a", "No such object: b/logs", http.StatusForbidden, nil, nil},
		{"message about another object and the object is listed", "logs/a", "No such object: b/logs", http.StatusOK, []string{"logs/a"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var methods []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.Method)
				status := http.StatusNotFound
				if r.Method == http.MethodGet {
					status = tc.lookup
					if prefix := r.URL.Query().Get("prefix"); prefix != tc.key {
						t.Errorf("the listing has the prefix %q, want %q", prefix, tc.key)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if status == http.StatusOK {
					listing := raw.Objects{Kind: "storage#objects"}
					for _, name := range tc.listed {
						listing.Items = append(listing.Items, &raw.Object{Name: name})
					}
					_ = json.NewEncoder(w).Encode(&listing)
					return
				}
				_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":%q,"errors":[{"message":%[2]q,"domain":"global","reason":"notFound"}]}}`, status, tc.message)
			}))
			t.Cleanup(server.Close)
			client, err := storage.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			g := &GCS{client: clientWrapper{client}, bucket: "b"}
			err = g.DeleteWithContext(t.Context(), tc.key)
			if err == nil {
				t.Fatal("the delete reports no error")
			}
			if !errors.Is(err, storage.ErrObjectNotExist) {
				t.Errorf("error = %v, which does not wrap the one of the delete", err)
			}
			for _, sentinel := range []error{common.ErrKeyNotFound, common.ErrBucketNotFound} {
				if is := errors.Is(err, sentinel); is != errors.Is(tc.want, sentinel) {
					t.Errorf("error = %v; is %v: %t", err, sentinel, is)
				}
			}
			want := []string{http.MethodDelete}
			if tc.lookup != 0 {
				want = append(want, http.MethodGet)
			}
			if !slices.Equal(methods, want) {
				t.Errorf("the delete sent %v, want %v", methods, want)
			}
		})
	}
}

func TestGCS_AddPolicy_InvalidID(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	err := g.AddPolicy(policy)
	if !errors.Is(err, common.ErrInvalidPolicy) {
		t.Fatalf("expected ErrInvalidPolicy, got %v", err)
	}
}

func TestGCS_AddPolicy_InvalidAction(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "invalid",
	}
	err := g.AddPolicy(policy)
	if !errors.Is(err, common.ErrInvalidPolicy) {
		t.Fatalf("expected ErrInvalidPolicy, got %v", err)
	}
}

func TestGCS_RemovePolicy(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	err := g.AddPolicy(policy)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// GCS lifecycle rules carry no IDs; GetPolicies synthesizes "rule-<index>" IDs.
	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(policies))
	}

	err = g.RemovePolicy(policies[0].ID)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	policies, err = g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 0 {
		t.Fatalf("expected 0 policies after removal, got %d", len(policies))
	}
}

func TestGCS_RemovePolicy_RemovesOnlyMatchingRule(t *testing.T) {
	g := newMockGCS()

	policy1 := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	policy2 := common.LifecyclePolicy{
		ID:        "policy2",
		Prefix:    "archive/",
		Retention: 30 * 24 * time.Hour,
		Action:    "archive",
	}
	if err := g.AddPolicy(policy1); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if err := g.AddPolicy(policy2); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Remove the first rule ("rule-0" == logs/ delete rule).
	if err := g.RemovePolicy("rule-0"); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy remaining, got %d", len(policies))
	}
	if policies[0].Prefix != "archive/" {
		t.Fatalf("expected the archive/ rule to remain, got prefix %q", policies[0].Prefix)
	}
	if policies[0].Action != "archive" {
		t.Fatalf("expected the archive rule to remain, got action %q", policies[0].Action)
	}
}

func TestGCS_RemovePolicy_NonExistent(t *testing.T) {
	g := newMockGCS()

	err := g.RemovePolicy("nonexistent")
	if !errors.Is(err, common.ErrPolicyNotFound) {
		t.Fatalf("expected ErrPolicyNotFound, got %v", err)
	}
}

func TestGCS_RemovePolicy_IndexOutOfRange(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	if err := g.AddPolicy(policy); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	err := g.RemovePolicy("rule-5")
	if !errors.Is(err, common.ErrPolicyNotFound) {
		t.Fatalf("expected ErrPolicyNotFound, got %v", err)
	}
}

func TestGCS_GetPolicies_Empty(t *testing.T) {
	g := newMockGCS()

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 0 {
		t.Fatalf("expected 0 policies, got %d", len(policies))
	}
}

func TestGCS_GetPolicies_Multiple(t *testing.T) {
	g := newMockGCS()
	policy1 := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	policy2 := common.LifecyclePolicy{
		ID:        "policy2",
		Prefix:    "archive/",
		Retention: 48 * time.Hour,
		Action:    "archive",
	}

	_ = g.AddPolicy(policy1)
	_ = g.AddPolicy(policy2)

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 2 {
		t.Fatalf("expected 2 policies, got %d", len(policies))
	}
}

// In-memory fakes for unit-testing GCS Put/Get/Delete/Archive.
type fakeObj struct {
	data      []byte
	err       bool
	writeErr  bool
	closeErr  bool
	deleteErr bool
	attrsErr  bool
	updateErr bool
	updated   *storage.ObjectAttrsToUpdate
	written   *storage.ObjectAttrs // the attributes of the last upload
}

func (f *fakeObj) NewWriter(ctx context.Context) io.WriteCloser {
	if f.writeErr {
		return &errorWriter{closeErr: f.closeErr}
	}
	return &nopWriteCloser{buf: &f.data, closeErr: f.closeErr}
}

func (f *fakeObj) NewAttrsWriter(ctx context.Context, attrs *storage.ObjectAttrs) io.WriteCloser {
	f.written = attrs
	return f.NewWriter(ctx)
}

func (f *fakeObj) NewReader(ctx context.Context) (io.ReadCloser, error) {
	if f.err {
		return nil, errReadError
	}
	return io.NopCloser(bytes.NewReader(f.data)), nil
}

func (f *fakeObj) Delete(ctx context.Context) error {
	if f.deleteErr {
		return errDelErr
	}
	f.data = nil
	return nil
}

func (f *fakeObj) Attrs(ctx context.Context) (*storage.ObjectAttrs, error) {
	if f.attrsErr {
		return nil, errAttrsError
	}
	if f.data == nil {
		return nil, errObjectNotExist
	}
	return &storage.ObjectAttrs{Name: "test", Size: int64(len(f.data))}, nil
}

func (f *fakeObj) Update(ctx context.Context, uattrs storage.ObjectAttrsToUpdate) (*storage.ObjectAttrs, error) {
	if f.updateErr {
		return nil, errAttrsError
	}
	if f.data == nil {
		return nil, errObjectNotExist
	}
	f.updated = &uattrs
	return &storage.ObjectAttrs{Name: "test", Size: int64(len(f.data))}, nil
}

type nopWriteCloser struct {
	buf      *[]byte
	closeErr bool
}

func (n *nopWriteCloser) Write(p []byte) (int, error) {
	*n.buf = append(*n.buf, p...)
	return len(p), nil
}

func (n *nopWriteCloser) Close() error {
	if n.closeErr {
		return errCloseError
	}
	return nil
}

type errorWriter struct {
	closeErr bool
}

func (e *errorWriter) Write(p []byte) (int, error) {
	return 0, errWriteError
}

func (e *errorWriter) Close() error {
	if e.closeErr {
		return errCloseError
	}
	return nil
}

type fakeIterator struct {
	objects []*storage.ObjectAttrs
	index   int
	err     error
}

func (f *fakeIterator) Next() (*storage.ObjectAttrs, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.index >= len(f.objects) {
		return nil, iterator.Done
	}
	obj := f.objects[f.index]
	f.index++
	return obj, nil
}

type fakeBucket struct {
	objs     map[string]*fakeObj
	iterator gcsIterator
}

func (b fakeBucket) Object(name string) gcsObject {
	if b.objs[name] == nil {
		b.objs[name] = &fakeObj{}
	}
	return b.objs[name]
}

func (b fakeBucket) Objects(ctx context.Context, query *storage.Query) gcsIterator {
	return b.iterator
}

func (b fakeBucket) Attrs(ctx context.Context) (*storage.BucketAttrs, error) {
	return &storage.BucketAttrs{
		Lifecycle: storage.Lifecycle{
			Rules: []storage.LifecycleRule{},
		},
	}, nil
}

func (b fakeBucket) Update(ctx context.Context, uattrs storage.BucketAttrsToUpdate) (*storage.BucketAttrs, error) {
	return &storage.BucketAttrs{}, nil
}

type fakeClient struct {
	b fakeBucket
}

func (c fakeClient) Bucket(name string) gcsBucket {
	return c.b
}

type mockArch struct {
	gotKey string
	got    []byte
	putErr error
}

func (m *mockArch) Put(k string, r io.Reader) error {
	if m.putErr != nil {
		return m.putErr
	}
	m.gotKey = k
	m.got, _ = io.ReadAll(r)
	return nil
}

func TestNew(t *testing.T) {
	s := New()
	if s == nil {
		t.Fatal("New() returned nil")
	}
	gcs, ok := s.(*GCS)
	if !ok {
		t.Fatal("New() did not return *GCS")
	}
	if gcs.client != nil {
		t.Fatal("New() should not initialize client")
	}
	if gcs.bucket != "" {
		t.Fatal("New() should not set bucket")
	}
}

func TestGCS_Configure_MissingBucket(t *testing.T) {
	g := &GCS{}
	err := g.Configure(map[string]string{}, noCreds)
	if err == nil {
		t.Fatal("expected error for missing bucket")
	}
	if err.Error() != "bucket not set" {
		t.Fatalf("expected 'bucket not set', got %v", err)
	}
}

func TestGCS_Configure_EmptyBucket(t *testing.T) {
	g := &GCS{}
	err := g.Configure(map[string]string{"bucket": ""}, noCreds)
	if err == nil {
		t.Fatal("expected error for empty bucket")
	}
	if err.Error() != "bucket not set" {
		t.Fatalf("expected 'bucket not set', got %v", err)
	}
}

func TestGCS_Configure_ClientAlreadySet(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc}

	// Configure should skip client creation if already set
	err := g.Configure(map[string]string{"bucket": "test-bucket"}, noCreds)
	if err != nil {
		t.Fatalf("config err: %v", err)
	}

	if g.bucket != "test-bucket" {
		t.Fatalf("bucket not set correctly: got %s", g.bucket)
	}
}

func TestGCS_Configure_ClientCreationError(t *testing.T) {
	// Save original function
	originalNewClient := gcsNewClient
	defer func() { gcsNewClient = originalNewClient }()

	// Mock gcsNewClient to return error
	gcsNewClient = func(ctx context.Context) (*storage.Client, error) {
		return nil, errClientCreationFailed
	}

	g := &GCS{}
	err := g.Configure(map[string]string{"bucket": "test-bucket"}, noCreds)
	if err == nil {
		t.Fatal("expected error from client creation")
	}
	if err.Error() != "client creation failed" {
		t.Fatalf("expected 'client creation failed', got %v", err)
	}
}

func TestGCS_PutGetDelete_Archive(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc}
	if err := g.Configure(map[string]string{"bucket": "b"}, noCreds); err != nil {
		t.Fatalf("config err: %v", err)
	}

	key := "k.txt"
	if err := g.Put(key, bytes.NewBufferString("data")); err != nil {
		t.Fatalf("put err: %v", err)
	}
	rc, err := g.Get(key)
	if err != nil {
		t.Fatalf("get err: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "data" {
		t.Fatalf("got %s", got)
	}

	ma := &mockArch{}
	if err := g.Archive(key, ma); err != nil {
		t.Fatalf("archive err: %v", err)
	}
	if ma.gotKey != key || string(ma.got) != "data" {
		t.Fatalf("archive mismatch")
	}

	if err := g.Delete(key); err != nil {
		t.Fatalf("delete err: %v", err)
	}
}

func TestGCS_Put_WriterError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {writeErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	err := g.Put("test-key", bytes.NewBufferString("data"))
	if err == nil {
		t.Fatal("expected error from writer")
	}
	if err.Error() != "write error" {
		t.Fatalf("expected 'write error', got %v", err)
	}
}

func TestGCS_Put_CloseError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {closeErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	err := g.Put("test-key", bytes.NewBufferString("data"))
	if err == nil {
		t.Fatal("expected error from close")
	}
	if err.Error() != "close error" {
		t.Fatalf("expected 'close error', got %v", err)
	}
}

func TestGCS_Get_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {err: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	_, err := g.Get("test-key")
	if err == nil {
		t.Fatal("expected error from reader")
	}
	if err.Error() != "read error" {
		t.Fatalf("expected 'read error', got %v", err)
	}
}

func TestGCS_Delete_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {deleteErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	err := g.Delete("test-key")
	if err == nil {
		t.Fatal("expected error from delete")
	}
	if err.Error() != "del err" {
		t.Fatalf("expected 'del err', got %v", err)
	}
}

func TestGCS_Archive_GetError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {err: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	ma := &mockArch{}
	err := g.Archive("test-key", ma)
	if err == nil {
		t.Fatal("expected error from Get in Archive")
	}
	if err.Error() != "read error" {
		t.Fatalf("expected 'read error', got %v", err)
	}
}

func TestGCS_Archive_PutError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {data: []byte("data")},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	ma := &mockArch{putErr: errPutFailed}
	err := g.Archive("test-key", ma)
	if err == nil {
		t.Fatal("expected error from Put in Archive")
	}
	if err.Error() != "put failed" {
		t.Fatalf("expected 'put failed', got %v", err)
	}
}

func TestWrappers_Bucket(t *testing.T) {
	// This test verifies the wrapper methods are properly invoked
	// We can't easily test the real storage.Client, but we can verify
	// that our wrapper correctly delegates
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	bucket := fc.Bucket("test-bucket")
	if bucket == nil {
		t.Fatal("Bucket() returned nil")
	}

	obj := bucket.Object("test-key")
	if obj == nil {
		t.Fatal("Object() returned nil")
	}
}

func TestWrappers_Object(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {data: []byte("test-data")},
	}
	fb := fakeBucket{objs: objs}
	obj := fb.Object("test-key")
	if obj == nil {
		t.Fatal("Object() returned nil")
	}

	// Verify we get the same object
	if fakeObj, ok := obj.(*fakeObj); ok {
		if string(fakeObj.data) != "test-data" {
			t.Fatalf("expected 'test-data', got %s", string(fakeObj.data))
		}
	} else {
		t.Fatal("Object() did not return expected type")
	}
}

func TestGCS_List_EmptyPrefix(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
			{Name: "file2.txt"},
			{Name: "dir/file3.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	keys, err := g.List("")
	if err != nil {
		t.Fatalf("Expected no error on List, got %v", err)
	}

	sort.Strings(keys)
	expected := []string{"dir/file3.txt", "file1.txt", "file2.txt"}
	sort.Strings(expected)

	if len(keys) != len(expected) {
		t.Fatalf("Expected %d keys, got %d", len(expected), len(keys))
	}

	for i, key := range keys {
		if key != expected[i] {
			t.Errorf("Expected key %s, got %s", expected[i], key)
		}
	}
}

func TestGCS_List_WithPrefix(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "logs/2023/file1.log"},
			{Name: "logs/2023/file2.log"},
			{Name: "logs/2024/file3.log"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	keys, err := g.List("logs/")
	if err != nil {
		t.Fatalf("Expected no error on List, got %v", err)
	}

	sort.Strings(keys)
	expected := []string{"logs/2023/file1.log", "logs/2023/file2.log", "logs/2024/file3.log"}
	sort.Strings(expected)

	if len(keys) != len(expected) {
		t.Fatalf("Expected %d keys, got %d", len(expected), len(keys))
	}

	for i, key := range keys {
		if key != expected[i] {
			t.Errorf("Expected key %s, got %s", expected[i], key)
		}
	}
}

func TestGCS_List_Empty(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	keys, err := g.List("nonexistent/")
	if err != nil {
		t.Fatalf("Expected no error on List, got %v", err)
	}

	if len(keys) != 0 {
		t.Errorf("Expected 0 keys, got %d", len(keys))
	}
}

func TestGCS_List_Error(t *testing.T) {
	iter := &fakeIterator{
		err: errListError,
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	_, err := g.List("")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if err.Error() != "list error" {
		t.Errorf("expected 'list error', got %v", err)
	}
}
