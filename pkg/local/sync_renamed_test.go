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
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestSyncRenamed: the flush works on every platform, also when a concurrent
// delete took the file or its directory away.
func TestSyncRenamed(t *testing.T) {
	root := openTestRoot(t, t.TempDir())
	if err := root.WriteFile("a", []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, names := range map[string][]string{
		"no name":          nil,
		"file":             {"a"},
		"file and sidecar": {"a", "a" + metadataSuffix},
		"directory gone":   {rootName("gone/a")},
	} {
		if err := syncRenamed(root, names...); err != nil {
			t.Errorf("%s: syncRenamed = %v", name, err)
		}
	}
}

// TestLocal_PersistentPolicyChangeOnThisPlatform: a policy in a file can be
// added, changed and removed on every platform the store runs on.
func TestLocal_PersistentPolicyChangeOnThisPlatform(t *testing.T) {
	l := &Local{}
	if err := l.Configure(map[string]string{"path": t.TempDir(), "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	policy := common.LifecyclePolicy{ID: "expire", Prefix: "logs/", Retention: time.Hour, Action: actionDelete}
	for range 2 {
		if err := l.AddPolicy(policy); err != nil {
			t.Fatalf("AddPolicy = %v", err)
		}
		policy.Retention *= 2
	}
	if err := l.RemovePolicy("expire"); err != nil {
		t.Fatalf("RemovePolicy = %v", err)
	}
	if policies, err := l.GetPolicies(); err != nil || len(policies) != 0 {
		t.Errorf("GetPolicies = %v, %v, want none", policies, err)
	}
}
