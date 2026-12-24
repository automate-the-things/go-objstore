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

package objstore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestApplyPolicies_LeavesProviderOnlyRules checks that a manual pass touches
// no object for a rule only the provider can apply, still lists the rule, and
// applies the plain policy beside it.
func TestApplyPolicies_LeavesProviderOnlyRules(t *testing.T) {
	store := initPolicyRecorder(t)
	for _, key := range []string{"keep/a", "logs/a"} {
		if err := store.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	archiver := &recordingArchiver{}
	store.policies = []common.LifecyclePolicy{
		{ID: "tagged", Retention: 1, Action: "delete", ProviderOnly: true},
		{ID: "tagged-archive", Retention: 1, Action: "archive", Destination: archiver, ProviderOnly: true},
		{ID: "plain", Prefix: "logs/", Retention: 1, Action: "delete"},
	}
	time.Sleep(time.Millisecond)

	if _, err := ApplyPolicies(context.Background(), "", nil); err != nil {
		t.Fatal(err)
	}

	for key, want := range map[string]bool{"keep/a": true, "logs/a": false} {
		got, err := store.Exists(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s exists = %v, want %v", key, got, want)
		}
	}
	if len(archiver.keys) != 0 {
		t.Errorf("archived %v, want nothing", archiver.keys)
	}
	if got, err := GetPolicies(""); err != nil || len(got) != 3 {
		t.Errorf("GetPolicies = %+v, %v, want every rule listed", got, err)
	}
}
