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

package storagefs_test

import (
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/policyfs"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

func newLocalStorageFS(t *testing.T) *storagefs.StorageFS {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	return storagefs.New(store)
}

// TestStorageFS_KeepsLifecyclePolicies builds the policy manager over a
// StorageFS. The local store refuses the staging names, so the save works only
// when ReplacesInPlace is forwarded.
func TestStorageFS_KeepsLifecyclePolicies(t *testing.T) {
	fs := newLocalStorageFS(t)

	manager, err := common.NewPersistentLifecycleManager(policyfs.New(fs), "policies.json")
	if err != nil {
		t.Fatalf("NewPersistentLifecycleManager: %v", err)
	}
	policy := common.LifecyclePolicy{ID: "old-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	if err := manager.AddPolicy(policy); err != nil {
		t.Fatalf("AddPolicy: %v", err)
	}

	second, err := common.NewPersistentLifecycleManager(policyfs.New(fs), "policies.json")
	if err != nil {
		t.Fatalf("second NewPersistentLifecycleManager: %v", err)
	}
	policies, err := second.GetPolicies()
	if err != nil {
		t.Fatalf("GetPolicies: %v", err)
	}
	if len(policies) != 1 || policies[0].ID != policy.ID || policies[0].Prefix != policy.Prefix ||
		policies[0].Retention != policy.Retention || policies[0].Action != policy.Action {
		t.Fatalf("policies of the second manager = %+v, want only %+v", policies, policy)
	}
}
