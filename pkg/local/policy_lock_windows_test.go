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
