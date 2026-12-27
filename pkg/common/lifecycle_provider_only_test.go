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
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
)

// heldPolicies is a manager that only answers GetPolicies.
type heldPolicies struct {
	LifecycleManager
	policies []LifecyclePolicy
}

func (h heldPolicies) GetPolicies() ([]LifecyclePolicy, error) { return h.policies, nil }

// TestCurrentPolicy_ProviderOnlyIsAnotherRule: a plain policy whose rule became
// one only the provider can apply is not held any more, though the policies
// look the same.
func TestCurrentPolicy_ProviderOnlyIsAnotherRule(t *testing.T) {
	plain := LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}
	for _, marked := range []bool{false, true} {
		now := plain
		if marked {
			providerrule.Mark(&now)
		}
		_, held, err := CurrentPolicy(heldPolicies{policies: []LifecyclePolicy{now}}, &plain)
		if err != nil || held == marked {
			t.Errorf("provider only %v: held = %v, %v, want %v", marked, held, err, !marked)
		}
	}
}

// TestPersistentLifecycleManager_RefusesProviderOnlyPolicy: a policy that lost
// the conditions of its rule is not stored, and the one it names stays.
func TestPersistentLifecycleManager_RefusesProviderOnlyPolicy(t *testing.T) {
	lm := refreshManager(t, newMockFileSystem())
	plain := LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	if err := lm.AddPolicy(plain); err != nil {
		t.Fatal(err)
	}
	marked := LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}
	providerrule.Mark(&marked)
	if err := lm.AddPolicy(marked); !errors.Is(err, ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy = %v, want ErrProviderOnlyPolicy", err)
	}
	held, err := lm.GetPolicies()
	if err != nil || len(held) != 1 || held[0].Prefix != plain.Prefix {
		t.Errorf("GetPolicies = %+v, %v, want the plain policy only", held, err)
	}
}

// TestEnforceablePolicies_LeavesProviderOnly: a pass that is given a marked
// policy does not act by it.
func TestEnforceablePolicies_LeavesProviderOnly(t *testing.T) {
	policies := []LifecyclePolicy{
		{ID: "tagged", Retention: time.Hour, Action: "delete"},
		{ID: "plain", Retention: time.Hour, Action: "delete"},
	}
	providerrule.Mark(&policies[0])
	got := EnforceablePolicies(t.Context(), policies)
	if len(got) != 1 || got[0].ID != "plain" {
		t.Errorf("EnforceablePolicies = %+v, want the plain policy only", got)
	}
}
