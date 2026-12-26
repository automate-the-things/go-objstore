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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLifecycle_TwoStores_ReplacedPolicyArchivesToLastDestination: two stores
// on one directory add the same archive policy, each with its own destination.
// Only the store that added it last archives, to its destination.
func TestLifecycle_TwoStores_ReplacedPolicyArchivesToLastDestination(t *testing.T) {
	dir := t.TempDir()
	first, second := persistentStore(t, dir), persistentStore(t, dir)
	keys := []string{"logs/a", "logs/b"}
	for _, key := range keys {
		putOldObject(t, first, key)
	}
	toFirst, toSecond := &archiveStore{}, &archiveStore{}
	mustAddPolicy(t, first, archivePolicy(toFirst))
	mustAddPolicy(t, second, archivePolicy(toSecond))

	logged := newPassRecorder()
	first.SetLogger(logged)
	first.processLifecycle(t.Context())
	if len(logged.warnings) != 1 || len(logged.errors) != 0 || logged.warnings[0]["policy_id"] != "archive-logs" {
		t.Errorf("the first store logged warnings %v and errors %v, want one warning for the policy", logged.warnings, logged.errors)
	}
	if len(toFirst.puts) != 0 || len(toSecond.puts) != 0 {
		t.Errorf("the pass of the first store sent %v and %v, want no copy", toFirst.puts, toSecond.puts)
	}
	for _, key := range keys {
		requireSource(t, first, key, true)
	}

	second.processLifecycle(t.Context())
	if len(toFirst.puts) != 0 {
		t.Errorf("the replaced destination got %v, want no copy", toFirst.puts)
	}
	if len(toSecond.puts) != len(keys) {
		t.Errorf("the last destination got %v, want one copy of each of %v", toSecond.puts, keys)
	}
	for _, key := range keys {
		// Only the end of a copy's name is the key.
		if !slices.ContainsFunc(toSecond.puts, func(name string) bool { return strings.HasSuffix(name, key) }) {
			t.Errorf("the last destination got %v, want a copy of %s", toSecond.puts, key)
		}
		requireSource(t, second, key, false)
	}
}

// TestLifecycle_TwoStores_ChangedPolicyKeepsObject: a pass has judged an
// object expired when another store on the directory removes the policy, or
// adds it with a retention the object has not reached. The object stays.
func TestLifecycle_TwoStores_ChangedPolicyKeepsObject(t *testing.T) {
	const key = "logs/a"
	policy := common.LifecyclePolicy{ID: "expire-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	longer := policy
	longer.Retention = 30 * 24 * time.Hour
	for name, change := range map[string]func(other *Local) error{
		"removed":          func(other *Local) error { return other.RemovePolicy(policy.ID) },
		"longer retention": func(other *Local) error { return other.AddPolicy(longer) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			first, second := persistentStore(t, dir), persistentStore(t, dir)
			putOldObject(t, first, key)
			mustAddPolicy(t, first, policy)
			judged := 0
			first.afterJudge = func(string) {
				judged++
				if err := change(second); err != nil {
					t.Error(err)
				}
			}
			first.processLifecycle(t.Context())
			if judged != 1 {
				t.Errorf("the pass judged %d objects expired, want 1", judged)
			}
			requireSource(t, first, key, true)
		})
	}
}
