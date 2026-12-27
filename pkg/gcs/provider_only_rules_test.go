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
	"encoding/json"
	"errors"
	"testing"

	"cloud.google.com/go/storage"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// sendBack is a policy as a client returns it: the ProviderOnly mark is on no
// wire message.
func sendBack(p common.LifecyclePolicy) common.LifecyclePolicy {
	p.ProviderOnly = false
	return p
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestGCS_AddPolicy_KeepsProviderOnlyRule: a listed rule that a policy does
// not state in full is neither replaced nor doubled when a client sends the
// policy back, also not after the client changed the prefix.
func TestGCS_AddPolicy_KeepsProviderOnlyRule(t *testing.T) {
	cond := storage.LifecycleCondition{AgeInDays: 30, MatchesPrefix: []string{"logs/"}}
	live := cond
	live.Liveness = storage.Archived
	remove := storage.LifecycleAction{Type: storage.DeleteAction}
	move := func(class string) storage.LifecycleAction {
		return storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: class}
	}
	tests := []struct {
		name         string
		rule         storage.LifecycleRule
		providerOnly bool
	}{
		{"delete", storage.LifecycleRule{Action: remove, Condition: cond}, false},
		{"archive", storage.LifecycleRule{Action: move("ARCHIVE"), Condition: cond}, false},
		{"nearline", storage.LifecycleRule{Action: move("NEARLINE"), Condition: cond}, true},
		{"coldline", storage.LifecycleRule{Action: move("COLDLINE"), Condition: cond}, true},
		{"old versions only", storage.LifecycleRule{Action: remove, Condition: live}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := &storage.BucketAttrs{Lifecycle: storage.Lifecycle{Rules: []storage.LifecycleRule{tt.rule}}}
			store := &GCS{bucket: "b", client: fixedAttrsClient{b: &fixedAttrsBucket{attrs: attrs}}}
			before := asJSON(t, attrs.Lifecycle.Rules)
			policies, err := store.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if len(policies) != 1 || policies[0].ProviderOnly != tt.providerOnly {
				t.Fatalf("policies = %+v, want one with ProviderOnly = %v", policies, tt.providerOnly)
			}
			err = store.AddPolicy(sendBack(policies[0]))
			if !tt.providerOnly {
				if err != nil {
					t.Fatalf("AddPolicy error = %v, want the rule replaced", err)
				}
				if n := len(attrs.Lifecycle.Rules); n != 1 {
					t.Errorf("%d rules after the replacement, want 1", n)
				}
				return
			}
			if !errors.Is(err, common.ErrProviderOnlyPolicy) {
				t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
			}
			moved, renamed := sendBack(policies[0]), sendBack(policies[0])
			moved.Prefix, renamed.ID = "", "mine"
			for _, p := range []common.LifecyclePolicy{moved, renamed} {
				if err := store.AddPolicy(p); !errors.Is(err, common.ErrProviderOnlyPolicy) {
					t.Errorf("AddPolicy(%+v) error = %v, want ErrProviderOnlyPolicy", p, err)
				}
			}
			if after := asJSON(t, attrs.Lifecycle.Rules); after != before {
				t.Errorf("rules = %s, want them unchanged: %s", after, before)
			}
		})
	}
}
