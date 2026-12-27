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
	"math"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
)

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
