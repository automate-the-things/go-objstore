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

//go:build unix || windows

package local

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/internal/filelock"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// leaveLock puts the lock file of an object in the bucket, as a process leaves it that
// ends during a change, and returns its path.
func leaveLock(t *testing.T, bucket, object string) string {
	t.Helper()
	dir := filepath.Join(bucket, filepath.Dir(object))
	require.NoError(t, os.MkdirAll(dir, 0750))
	name := filepath.Join(dir, lockName(filepath.Base(object)))
	require.NoError(t, os.WriteFile(name, nil, 0600))
	return name
}

// A bucket in which only unused lock files are left is empty.
func TestDeleteBucketRemovesUnusedLocks(t *testing.T) {
	buckets, root := newBuckets(t, nil)
	require.NoError(t, buckets.CreateBucket(t.Context(), "bkt"))
	leaveLock(t, filepath.Join(root, "bkt"), "object")
	leaveLock(t, filepath.Join(root, "bkt"), "a/b/object")

	require.NoError(t, buckets.DeleteBucket(t.Context(), "bkt"))
	assert.NoDirExists(t, filepath.Join(root, "bkt"))
}

// A lock file that a change holds stays and keeps the bucket, until the change ends.
func TestDeleteBucketKeepsHeldLock(t *testing.T) {
	buckets, root := newBuckets(t, nil)
	require.NoError(t, buckets.CreateBucket(t.Context(), "bkt"))
	name := leaveLock(t, filepath.Join(root, "bkt"), "a/object")
	holder, err := os.OpenFile(name, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Close() })
	require.NoError(t, filelock.Lock(holder, false))

	require.ErrorIs(t, buckets.DeleteBucket(t.Context(), "bkt"), common.ErrBucketNotEmpty)
	assert.FileExists(t, name)

	require.NoError(t, holder.Close())
	require.NoError(t, buckets.DeleteBucket(t.Context(), "bkt"))
}

// A bucket with an object stays with the object, and so does one with a file of another
// kind at the name of a lock file.
func TestDeleteBucketKeepsContentBesideLocks(t *testing.T) {
	buckets, root := newBuckets(t, nil)
	require.NoError(t, buckets.CreateBucket(t.Context(), "bkt"))
	store, err := buckets.Bucket(t.Context(), "bkt")
	require.NoError(t, err)
	require.NoError(t, store.Put("a/object", strings.NewReader("content")))
	leaveLock(t, filepath.Join(root, "bkt"), "a/object")
	require.ErrorIs(t, buckets.DeleteBucket(t.Context(), "bkt"), common.ErrBucketNotEmpty)
	body, err := store.Get("a/object")
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.NoError(t, store.Delete("a/object"))

	link := filepath.Join(root, "bkt", lockName("link"))
	if err := os.Symlink("elsewhere", link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	require.ErrorIs(t, buckets.DeleteBucket(t.Context(), "bkt"), common.ErrBucketNotEmpty)
	require.NoError(t, os.Remove(link))
	require.NoError(t, buckets.DeleteBucket(t.Context(), "bkt"))
}
