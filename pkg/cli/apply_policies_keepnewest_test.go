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

package cli

import (
	"slices"
	"testing"
	"time"
)

// TestApplyPoliciesCommand_LocalKeepsNewestSets: the command runs the pass of
// the servers, so it keeps the newest complete set and removes whole sets only.
func TestApplyPoliciesCommand_LocalKeepsNewestSets(t *testing.T) {
	store := newRuleStore(t, "a/1/_COMPLETE", "a/1/x", "a/2/_COMPLETE", "a/2/x", "a/3/x", "a/4/x", "a/direct")
	store.policies[0].KeepNewest = 1
	for key, age := range map[string]time.Duration{
		"a/2/_COMPLETE": 24 * time.Hour,
		"a/2/x":         47 * time.Hour,
		"a/4/x":         time.Minute,
	} {
		store.metadata[key].LastModified = time.Now().Add(-age)
	}
	if err := store.command().ApplyPoliciesCommand(); err != nil {
		t.Fatal(err)
	}
	if got, want := store.keys(), []string{"a/2/_COMPLETE", "a/2/x", "a/4/x", "a/direct"}; !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
}
