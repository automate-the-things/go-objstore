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
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestAddPolicy_RefusesBadKeepNewest: a policy with a bad count does not reach a
// backend that accepts every policy.
func TestAddPolicy_RefusesBadKeepNewest(t *testing.T) {
	good := common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Hour, Action: "delete", KeepNewest: 1}
	store := initPolicyRecorder(t)
	for name, spoil := range map[string]func(p *common.LifecyclePolicy){
		"negative count":   func(p *common.LifecyclePolicy) { p.KeepNewest = -1 },
		"archive action":   func(p *common.LifecyclePolicy) { p.Action = "archive" },
		"zero retention":   func(p *common.LifecyclePolicy) { p.Retention = 0 },
		"no closing slash": func(p *common.LifecyclePolicy) { p.Prefix = "a" },
	} {
		policy := good
		spoil(&policy)
		if err := AddPolicy("", policy); !errors.Is(err, common.ErrInvalidPolicy) || !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("%s: AddPolicy() = %v, want ErrInvalidPolicy and ErrInvalidArgument", name, err)
		}
	}
	if len(store.policies) != 0 {
		t.Errorf("a refused policy reached the backend: %+v", store.policies)
	}
	if err := AddPolicy("", good); err != nil || len(store.policies) != 1 || store.policies[0] != good {
		t.Errorf("AddPolicy() = %v, the backend holds %+v, want %+v", err, store.policies, good)
	}
}
