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
	"os"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// readPolicies lists the policies of the bucket through a store that names its
// policy file policyFile, which leaves the lock file of that name behind.
func readPolicies(t *testing.T, root, bucket, policyFile string) *Buckets {
	t.Helper()
	b, err := NewBuckets(map[string]string{
		"bucketRoot":           root,
		"lifecycleManagerType": "persistent",
		"lifecyclePolicyFile":  policyFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.CreateBucket(t.Context(), bucket); err != nil && !errors.Is(err, common.ErrBucketAlreadyExists) {
		t.Fatal(err)
	}
	st, err := b.Bucket(t.Context(), bucket)
	if err != nil {
		t.Fatal(err)
	}
	l := st.(*Local)
	t.Cleanup(l.Close)
	if policies, err := l.GetPolicies(); err != nil || len(policies) != 0 {
		t.Fatalf("GetPolicies() = %v, %v, want none", policies, err)
	}
	name, err := common.PolicyFileName(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, bucket, common.PolicyLockName(name))); err != nil {
		t.Fatalf("the lock file of the policies: %v", err)
	}
	return b
}

// TestBuckets_DeleteBucketAfterPolicyFileRenamed: the lock files of every
// policy file name the settings ever had do not make a bucket one with
// something in it.
func TestBuckets_DeleteBucketAfterPolicyFileRenamed(t *testing.T) {
	root := t.TempDir()
	var b *Buckets
	for _, policyFile := range []string{"old.json", "conf/rules/old.json", "", "new.json"} {
		b = readPolicies(t, root, "renamed", policyFile)
	}
	if err := b.DeleteBucket(t.Context(), "renamed"); err != nil {
		t.Errorf("DeleteBucket() = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "renamed")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("directory of the deleted bucket: %v, want none", err)
	}
}

// TestBuckets_DeleteBucketOldPolicyLockHeld: a store that still runs with the
// old policy file name keeps the bucket in use.
func TestBuckets_DeleteBucketOldPolicyLockHeld(t *testing.T) {
	requireFileLock(t)
	root := t.TempDir()
	readPolicies(t, root, "used", "old.json")
	b := readPolicies(t, root, "used", "new.json")

	dir, err := os.OpenRoot(filepath.Join(root, "used"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	policyFile, err := common.PolicyFileName("old.json")
	if err != nil {
		t.Fatal(err)
	}
	release, err := (&localFileSystem{root: dir}).LockPolicyFile(common.PolicyLockName(policyFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBucket(t.Context(), "used"); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("DeleteBucket() while the old lock is held = %v, want ErrUnavailable", err)
	}
	release()
	if err := b.DeleteBucket(t.Context(), "used"); err != nil {
		t.Errorf("DeleteBucket() after the release = %v", err)
	}
}

// TestBuckets_DeleteBucketKeepsFilesLikePolicyLocks: a file that is not
// certainly a lock file of the store stays, and so does the bucket.
func TestBuckets_DeleteBucketKeepsFilesLikePolicyLocks(t *testing.T) {
	for name, tc := range map[string]struct{ file, content string }{
		"with content":                {".tmp-lifecycle/.tmp-old.json.lock", "notes"},
		"default name with content":   {".tmp-.lifecycle-policies.json.lock", "notes"},
		"without the prefix":          {".tmp-lifecycle/old.json.lock", ""},
		"without the suffix":          {".tmp-lifecycle/.tmp-old.json.locked", ""},
		"without a policy file name":  {".tmp-lifecycle/conf/.tmp-.lock", ""},
		"of a name no policy has":     {".tmp-lifecycle/.tmp-.tmp-old.lock", ""},
		"outside the directory":       {".tmp-old.json.lock", ""},
		"in an ordinary directory":    {"conf/.tmp-old.json.lock", ""},
		"default name in policy tree": {".tmp-lifecycle/.tmp-.lifecycle-policies.json.lock", ""},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			b := readPolicies(t, root, "kept", "new.json")
			file := filepath.Join(root, "kept", filepath.FromSlash(tc.file))
			if err := os.MkdirAll(filepath.Dir(file), 0750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			if err := b.DeleteBucket(t.Context(), "kept"); !errors.Is(err, common.ErrBucketNotEmpty) {
				t.Errorf("DeleteBucket() = %v, want ErrBucketNotEmpty", err)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != tc.content {
				t.Errorf("file after DeleteBucket = %q, %v, want it unchanged", got, err)
			}
		})
	}
}

// TestBuckets_DeleteBucketFollowsNoPolicyLink: a symbolic link where the policy
// directory or a lock file belongs is not the store's, and what it leads to in
// another bucket stays.
func TestBuckets_DeleteBucketFollowsNoPolicyLink(t *testing.T) {
	for name, link := range map[string]struct{ target, name string }{
		"directory": {"../other/.tmp-lifecycle", ".tmp-lifecycle"},
		"lock file": {"../other/.tmp-lifecycle/.tmp-old.json.lock", ".tmp-.lifecycle-policies.json.lock"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			b := readPolicies(t, root, "other", "old.json")
			if err := b.CreateBucket(t.Context(), "linked"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.FromSlash(link.target), filepath.Join(root, "linked", link.name)); err != nil {
				t.Skipf("needs symbolic links: %v", err)
			}
			if err := b.DeleteBucket(t.Context(), "linked"); !errors.Is(err, common.ErrBucketNotEmpty) {
				t.Errorf("DeleteBucket() = %v, want ErrBucketNotEmpty", err)
			}
			if _, err := os.Lstat(filepath.Join(root, "linked", link.name)); err != nil {
				t.Errorf("the link after DeleteBucket: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "other", ".tmp-lifecycle", ".tmp-old.json.lock")); err != nil {
				t.Errorf("the lock file of the other bucket: %v", err)
			}
		})
	}
}
