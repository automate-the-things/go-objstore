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

//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package local

import (
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestPolicyChange_RefusedWithoutFileLock: a platform without file locks
// refuses a policy change before anything of it is written, and still reads
// the policies.
func TestPolicyChange_RefusedWithoutFileLock(t *testing.T) {
	l := new(Local)
	if err := l.Configure(map[string]string{"path": t.TempDir(), "lifecycleManagerType": "persistent"}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	policy := common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}
	if err := l.AddPolicy(policy); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("AddPolicy() = %v, want ErrNotSupported", err)
	}
	if err := l.RemovePolicy("p"); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("RemovePolicy() = %v, want ErrNotSupported", err)
	}
	for _, name := range []string{common.LifecyclePolicyFile, common.PolicyStagingName(common.LifecyclePolicyFile)} {
		if _, err := l.root.Stat(rootName(name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the refused change left %s (stat: %v)", name, err)
		}
	}
	if policies, err := l.GetPolicies(); err != nil || len(policies) != 0 {
		t.Errorf("GetPolicies() = %+v, %v, want none", policies, err)
	}
}

// TestLockPolicyFileContext_ReportsNoLock: a lifecycle pass is told that it does
// not have the lock.
func TestLockPolicyFileContext_ReportsNoLock(t *testing.T) {
	lfs := &localFileSystem{root: openTestRoot(t, t.TempDir())}
	if _, err := lfs.LockPolicyFileContext(t.Context(), policyLockName(common.LifecyclePolicyFile)); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("LockPolicyFileContext() = %v, want ErrNotSupported", err)
	}
}
