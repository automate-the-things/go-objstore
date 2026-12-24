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

package common

import (
	"bytes"
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

const maxRetentionSeconds = int64(math.MaxInt64 / time.Second)

func TestRetentionFromSeconds(t *testing.T) {
	for _, n := range []int64{0, -1, math.MinInt64, maxRetentionSeconds + 1, math.MaxInt64} {
		if d, err := RetentionFromSeconds(n); !errors.Is(err, ErrInvalidRetention) || !errors.Is(err, ErrInvalidArgument) || d != 0 {
			t.Errorf("RetentionFromSeconds(%d) = %v, %v, want ErrInvalidRetention", n, d, err)
		}
	}
	for n, want := range map[int64]time.Duration{
		1:                   time.Second,
		86400:               24 * time.Hour,
		maxRetentionSeconds: time.Duration(maxRetentionSeconds) * time.Second,
	} {
		if d, err := RetentionFromSeconds(n); err != nil || d != want {
			t.Errorf("RetentionFromSeconds(%d) = %v, %v, want %v", n, d, err, want)
		}
	}
}

func TestRetentionFromDays(t *testing.T) {
	const maxDays = int64(math.MaxInt64 / (24 * time.Hour))
	for _, n := range []int64{0, -1, math.MinInt64, maxDays + 1, math.MaxInt64} {
		if d, err := RetentionFromDays(n); !errors.Is(err, ErrInvalidRetention) || d != 0 {
			t.Errorf("RetentionFromDays(%d) = %v, %v, want ErrInvalidRetention", n, d, err)
		}
	}
	for n, want := range map[int64]time.Duration{
		1:       24 * time.Hour,
		30:      720 * time.Hour,
		maxDays: time.Duration(maxDays) * 24 * time.Hour,
	} {
		if d, err := RetentionFromDays(n); err != nil || d != want {
			t.Errorf("RetentionFromDays(%d) = %v, %v, want %v", n, d, err, want)
		}
	}
}

// TestPersistentLifecycleManager_RefusesBadRetention checks that a refused
// policy changes neither the stored policy with its ID nor the policy file.
func TestPersistentLifecycleManager_RefusesBadRetention(t *testing.T) {
	const file = "policies.json"
	for _, action := range []string{"delete", "archive"} {
		for _, retention := range []time.Duration{0, -time.Hour} {
			t.Run(action+"/"+retention.String(), func(t *testing.T) {
				fs := newMockFileSystem()
				lm, err := NewPersistentLifecycleManager(fs, file)
				if err != nil {
					t.Fatal(err)
				}
				if err := lm.AddPolicy(LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Hour, Action: "delete"}); err != nil {
					t.Fatal(err)
				}
				saved := bytes.Clone(fs.getData(file))

				for _, id := range []string{"p", "new"} {
					err := lm.AddPolicy(LifecyclePolicy{ID: id, Prefix: "b/", Retention: retention, Action: action})
					if !errors.Is(err, ErrInvalidRetention) {
						t.Errorf("AddPolicy(%s) error = %v, want ErrInvalidRetention", id, err)
					}
				}

				got, err := lm.GetPolicies()
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 1 || got[0].Prefix != "a/" || got[0].Retention != time.Hour {
					t.Errorf("policies = %+v, want the first policy unchanged", got)
				}
				if !bytes.Equal(saved, fs.getData(file)) {
					t.Error("a refused policy changed the policy file")
				}
			})
		}
	}
}

// TestPersistentLifecycleManager_LoadsBadRetention checks that a policy file
// written before the check still loads, so its policies can be listed and
// removed.
func TestPersistentLifecycleManager_LoadsBadRetention(t *testing.T) {
	fs := newMockFileSystem()
	fs.setData("policies.json", []byte(`{"policies":[
		{"ID":"zero","Prefix":"a/","Retention":0,"Action":"delete"},
		{"ID":"good","Prefix":"b/","Retention":3600000000000,"Action":"delete"}]}`))
	lm, err := NewPersistentLifecycleManager(fs, "policies.json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got, _ := lm.GetPolicies(); len(got) != 2 {
		t.Fatalf("policies = %+v, want both", got)
	}
	if err := lm.RemovePolicy("zero"); err != nil {
		t.Fatal(err)
	}
	if got, _ := lm.GetPolicies(); len(got) != 1 || got[0].Retention != time.Hour {
		t.Errorf("policies = %+v, want the good one", got)
	}
}

// TestEnforceablePolicies_LeavesProviderOnly checks that a pass never gets a
// policy only its provider can apply, and that the policy file, which cannot
// hold the mark, refuses one.
func TestEnforceablePolicies_LeavesProviderOnly(t *testing.T) {
	marked := LifecyclePolicy{ID: "tagged", Retention: time.Hour, Action: "delete", ProviderOnly: true}
	plain := LifecyclePolicy{ID: "plain", Prefix: "a/", Retention: time.Hour, Action: "delete"}

	got := EnforceablePolicies(context.Background(), []LifecyclePolicy{marked, plain})
	if len(got) != 1 || got[0].ID != "plain" {
		t.Errorf("enforceable = %+v, want only the plain policy", got)
	}

	lm, err := NewPersistentLifecycleManager(newMockFileSystem(), "policies.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := lm.AddPolicy(marked); !errors.Is(err, ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
	}
	if got, err := lm.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}
