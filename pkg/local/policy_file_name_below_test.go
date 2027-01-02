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
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestBelowPolicyFile: only a key below the name of a policy file at the top of
// the store is refused for it, however the key spells that name.
func TestBelowPolicyFile(t *testing.T) {
	for key, want := range map[string]bool{
		common.LifecyclePolicyFile + "/snapshot":   true,
		common.ReplicationPolicyFile + "/a/b":      true,
		"./" + common.LifecyclePolicyFile + "/x":   true,
		common.LifecyclePolicyFile + `\x`:          true,
		`.\` + common.ReplicationPolicyFile + `\x`: true,
		".Lifecycle-Policies.JSON/x":               true,
		"a/" + common.LifecyclePolicyFile + "/x":   false,
		common.LifecyclePolicyFile + ".bak/x":      false,
		"logs/a":                                   false,
		// The policy files themselves are for common.ValidateKey to refuse.
		common.LifecyclePolicyFile:          false,
		"./" + common.ReplicationPolicyFile: false,
		common.LifecyclePolicyFile + "/":    false,
	} {
		if got := belowPolicyFile(key); got != want {
			t.Errorf("belowPolicyFile(%q) = %v, want %v", key, got, want)
		}
	}
}
