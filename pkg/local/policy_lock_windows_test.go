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
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLockPolicyFile_OneHolder: a second holder of the policy lock waits until
// the first one releases it, and the bucket is not deleted meanwhile.
func TestLockPolicyFile_OneHolder(t *testing.T) {
	b, err := NewBuckets(map[string]string{settingBucketRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := b.CreateBucket(ctx, "bucket"); err != nil {
		t.Fatal(err)
	}
	dir, err := b.dir.OpenRoot("bucket")
	if err != nil {
		t.Fatal(err)
	}
	policies := &localFileSystem{root: dir}
	name := policyLockName(common.LifecyclePolicyFile)
	release, err := policies.LockPolicyFile(name)
	if err != nil {
		t.Fatal(err)
	}

	if err := b.DeleteBucket(ctx, "bucket"); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("DeleteBucket() = %v while the policy file is locked, want ErrUnavailable", err)
	}
	second := make(chan error, 1)
	go func() {
		release, err := policies.LockPolicyFile(name)
		if err == nil {
			release()
		}
		second <- err
	}()
	select {
	case err := <-second:
		t.Errorf("the second LockPolicyFile() returned %v while the first one holds the lock", err)
		release()
	case <-time.After(200 * time.Millisecond):
		release()
		if err := <-second; err != nil {
			t.Errorf("the second LockPolicyFile() = %v after the release", err)
		}
	}

	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBucket(ctx, "bucket"); err != nil {
		t.Errorf("DeleteBucket() = %v after the release", err)
	}
}

// TestLockPolicyFileContext_SameLock: the lock a lifecycle pass takes is the one
// a policy change holds. The wait for it ends with the context.
func TestLockPolicyFileContext_SameLock(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	policies := &localFileSystem{root: root}
	name := policyLockName(common.LifecyclePolicyFile)
	release, err := policies.LockPolicyFile(name)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if unlock, err := policies.LockPolicyFileContext(ctx, name); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("LockPolicyFileContext() = %v while a change holds the lock, want DeadlineExceeded", err)
		if err == nil {
			unlock()
		}
	}
	release()

	unlock, err := policies.LockPolicyFileContext(t.Context(), name)
	if err != nil {
		t.Fatalf("LockPolicyFileContext() = %v after the release", err)
	}
	file, err := root.OpenFile(rootName(name), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if locked, err := tryLockPolicyFile(file); locked || err != nil {
		t.Errorf("tryLockPolicyFile() = %v, %v while a pass holds the lock, want false", locked, err)
	}
	unlock()
}
