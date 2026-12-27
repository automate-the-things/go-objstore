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
