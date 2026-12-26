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
	"slices"
	"testing"
)

// TestPolicyLockName_NeverAStagingName: a save renames its staging file away,
// so a staging name that is also the lock name of another policy file would
// let two writers of that file hold two locks.
func TestPolicyLockName_NeverAStagingName(t *testing.T) {
	names := []string{
		LifecyclePolicyFile, "rules", "rules.lock", "rules.staging", "rules.lock.staging", "rules.staging.lock",
		"conf/rules", "conf/rules.lock", "conf/rules.staging",
		policyLockSuffix, policyStagingSuffix, "objstore", "objstore-archive", "objstore-archive-id",
	}
	for _, locked := range names {
		for _, saved := range names {
			if lock := PolicyLockName(locked); SameKey(lock, PolicyStagingName(saved)) {
				t.Errorf("the lock file of %q and the staging file of %q are both %q", locked, saved, lock)
			}
		}
		if ValidateKey(PolicyLockName(locked)) == nil || ValidateKey(PolicyStagingName(locked)) == nil {
			t.Errorf("%q: an object key can name its lock or staging file", locked)
		}
	}

	// The store's own files, in the directory of the default policy file.
	own := []string{StoreLockName, TempFilePrefix + "objstore-archive.lock", TempFilePrefix + "objstore-archive-id"}
	for _, name := range []string{PolicyLockName(LifecyclePolicyFile), PolicyStagingName(LifecyclePolicyFile)} {
		if slices.Contains(own, name) {
			t.Errorf("the default policy file uses the store's file %q", name)
		}
	}
}
