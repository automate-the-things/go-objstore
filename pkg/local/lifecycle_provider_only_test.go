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

package local

import (
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLifecycleManager_RefusesProviderOnlyPolicy: a policy that does not state
// its rule in full is not stored in memory, since it matches more objects than
// the rule does.
func TestLifecycleManager_RefusesProviderOnlyPolicy(t *testing.T) {
	lm := NewLifecycleManager()
	policy := common.LifecyclePolicy{ID: "logs", Prefix: "logs/", Retention: time.Hour, Action: actionDelete}
	marked := policy
	providerrule.Mark(&marked)
	if err := lm.AddPolicy(marked); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy = %v, want ErrProviderOnlyPolicy", err)
	}
	policies, err := lm.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(policies) != 0 {
		t.Errorf("GetPolicies = %+v, want none", policies)
	}
	if err := lm.AddPolicy(policy); err != nil {
		t.Errorf("AddPolicy of a plain policy = %v", err)
	}
}
