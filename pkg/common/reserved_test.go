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

package common_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestPolicyFileName: the policy file setting has one cleaned name that no
// object can have, and a setting without one is refused.
func TestPolicyFileName(t *testing.T) {
	accepted := map[string]string{
		"":                           common.LifecyclePolicyFile,
		common.LifecyclePolicyFile:   common.LifecyclePolicyFile,
		"./.Lifecycle-Policies.json": common.LifecyclePolicyFile,
		".tmp-lifecycle/.LIFECYCLE-policies.json": common.LifecyclePolicyFile,
		"policies.json":                           ".tmp-lifecycle/policies.json",
		"./conf//policies.json":                   ".tmp-lifecycle/conf/policies.json",
		`conf\policies.json`:                      ".tmp-lifecycle/conf/policies.json",
		"/policies.json":                          ".tmp-lifecycle/policies.json",
		"conf/..policies.json":                    ".tmp-lifecycle/conf/..policies.json",
		".objstore.lock":                          ".tmp-lifecycle/.objstore.lock",
		".tmp-lifecycle/policies.json":            ".tmp-lifecycle/policies.json",
		`./.tmp-lifecycle\conf//policies.json`:    ".tmp-lifecycle/conf/policies.json",
		".tmp-lifecycle/.lifecycle-policies.json": common.LifecyclePolicyFile,
	}
	for setting, want := range accepted {
		got, err := common.PolicyFileName(setting)
		if err != nil || got != want {
			t.Errorf("PolicyFileName(%q) = %q, %v, want %q", setting, got, err, want)
		}
		if again, err := common.PolicyFileName(got); err != nil || again != got {
			t.Errorf("PolicyFileName(%q) = %q, %v, want its own result unchanged", got, again, err)
		}
		// Every instance refuses the name as a key, whatever its settings.
		if err := common.ValidateKey(got); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("ValidateKey(%q) = %v, want ErrInvalidArgument", got, err)
		}
	}

	refused := []string{
		"..",
		"sub/../policies.json",
		`sub\..\policies.json`,
		"../policies.json",
		".",
		"/",
		"policies\x00.json",
		"a.metadata.json",
		"A.Metadata.JSON",
		".tmp-x",
		".tmp-lifecycle",
		"./.tmp-lifecycle/",
		".tmp-lifecycle/..",
		".tmp-lifecycle/.tmp-x",
		".tmp-lifecycle/.tmp-lifecycle/policies.json",
		".tmp-lifecycle/a.metadata.json",
		".tmp-lifecycle/" + common.StoreLockName,
		".tmp-lifecycle/" + common.ReplicationPolicyFile,
		".tmp-lifecycle/" + common.MultipartPrefix + "policies.json",
		"conf/.tmp-lifecycle/policies.json",
		"conf/.tmp-x",
		common.MultipartPrefix + "policies.json",
		"./" + strings.ToUpper(common.MultipartPrefix) + "policies.json",
		common.ReplicationPolicyFile,
		common.StoreLockName,
		"./" + common.StoreLockName,
		"conf/" + common.StoreLockName,
	}
	for _, setting := range refused {
		got, err := common.PolicyFileName(setting)
		if !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("PolicyFileName(%q) = %q, %v, want ErrInvalidArgument", setting, got, err)
			continue
		}
		if !strings.Contains(err.Error(), strconv.Quote(setting)) {
			t.Errorf("PolicyFileName(%q) = %v, want the setting quoted", setting, err)
		}
	}
}

// TestValidateKey_BelowPolicyFile: a key below the name of a policy file is an
// ordinary key for a store without files. The local backend refuses it itself.
func TestValidateKey_BelowPolicyFile(t *testing.T) {
	for _, key := range []string{
		common.LifecyclePolicyFile + "/snapshot",
		common.ReplicationPolicyFile + "/a/b",
		common.LifecyclePolicyFile + `\x`,
	} {
		if err := common.ValidateKey(key); err != nil {
			t.Errorf("ValidateKey(%q) = %v, want nil", key, err)
		}
	}
}
