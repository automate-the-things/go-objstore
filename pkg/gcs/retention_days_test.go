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

package gcs

import (
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
)

// TestAddPolicy_RoundsRetentionUpToDays: the rule that is sent counts whole
// days and never acts earlier than the policy asks.
func TestAddPolicy_RoundsRetentionUpToDays(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		for _, tt := range []struct {
			retention time.Duration
			days      int64
		}{
			{time.Second, 1},
			{24 * time.Hour, 1},
			{36 * time.Hour, 2},
			{48 * time.Hour, 2},
			{48*time.Hour + 1, 3},
			{1<<63 - 1, 106752},
		} {
			t.Run(action+" after "+tt.retention.String(), func(t *testing.T) {
				bucket := &fixedAttrsBucket{attrs: &storage.BucketAttrs{}}
				store := &GCS{client: fixedAttrsClient{b: bucket}, bucket: "b"}
				if err := store.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: tt.retention, Action: action}); err != nil {
					t.Fatal(err)
				}
				if len(bucket.attrs.Lifecycle.Rules) != 1 {
					t.Fatalf("rules sent = %+v, want one", bucket.attrs.Lifecycle.Rules)
				}
				if got := bucket.attrs.Lifecycle.Rules[0].Condition.AgeInDays; got != tt.days {
					t.Errorf("age sent = %d days, want %d", got, tt.days)
				}
			})
		}
	}
}
