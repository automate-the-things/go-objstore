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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// mustCreateBucket makes the bucket and returns its store.
func mustCreateBucket(t *testing.T, b *Buckets, name string) *Local {
	t.Helper()
	if err := b.CreateBucket(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	return mustBucket(t, b, name)
}

// mustBucket returns the store of an existing bucket.
func mustBucket(t *testing.T, b *Buckets, name string) *Local {
	t.Helper()
	st, err := b.Bucket(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return st.(*Local)
}

// addExpiry saves a policy that deletes the objects below prefix once they are
// older than retention.
func addExpiry(t *testing.T, l *Local, prefix string, retention time.Duration) {
	t.Helper()
	policy := common.LifecyclePolicy{ID: "expire", Prefix: prefix, Retention: retention, Action: "delete"}
	if err := l.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
}

func TestBuckets_BucketReturnsHeldStore(t *testing.T) {
	const bucket = "bkt"

	t.Run("same store on each call", func(t *testing.T) {
		b, _ := newBuckets(t, nil)
		defer b.Close()
		first := mustCreateBucket(t, b, bucket)
		other := mustCreateBucket(t, b, "other")
		if first == other {
			t.Fatal("two buckets have one store")
		}
		if mustBucket(t, b, bucket) != first {
			t.Error("a second call returned another store")
		}
	})

	t.Run("same store for concurrent first calls", func(t *testing.T) {
		b, _ := newBuckets(t, nil)
		defer b.Close()
		if err := b.CreateBucket(t.Context(), bucket); err != nil {
			t.Fatal(err)
		}
		stores := make([]common.Storage, 8)
		var wg sync.WaitGroup
		for i := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				stores[i], _ = b.Bucket(t.Context(), bucket)
			}()
		}
		wg.Wait()
		for i, st := range stores {
			if st == nil || st != stores[0] {
				t.Errorf("call %d returned %p, want the store %p", i, st, stores[0])
			}
		}
	})

	t.Run("upload goes on across calls", func(t *testing.T) {
		b, _ := newBuckets(t, nil)
		defer b.Close()
		id, err := mustCreateBucket(t, b, bucket).InitiateMultipartUpload(t.Context(), "big", nil)
		if err != nil {
			t.Fatal(err)
		}
		part, err := mustBucket(t, b, bucket).UploadPart(t.Context(), "big", id, 1, strings.NewReader("part"), 4)
		if err != nil {
			t.Fatal(err)
		}
		parts := []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}
		if err := mustBucket(t, b, bucket).CompleteMultipartUpload(t.Context(), "big", id, parts); err != nil {
			t.Fatal(err)
		}
		wantContent(t, mustBucket(t, b, bucket), "big", "part")
	})

	t.Run("new store after delete and create", func(t *testing.T) {
		b, root := newBuckets(t, nil)
		defer b.Close()
		stale := mustCreateBucket(t, b, bucket)
		if err := b.DeleteBucket(t.Context(), bucket); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Bucket(t.Context(), bucket); !errors.Is(err, common.ErrBucketNotFound) {
			t.Errorf("Bucket() of the deleted bucket = %v, want ErrBucketNotFound", err)
		}
		fresh := mustCreateBucket(t, b, bucket)
		if fresh == stale {
			t.Fatal("the store of the deleted bucket came back")
		}
		if err := stale.Put("k", strings.NewReader("x")); !errors.Is(err, os.ErrClosed) {
			t.Errorf("Put() on the store of the deleted bucket = %v, want os.ErrClosed", err)
		}
		if _, err := os.Stat(filepath.Join(root, bucket, "k")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("object of the deleted bucket's store in the new bucket: %v, want none", err)
		}
		if err := fresh.Put("k", strings.NewReader("new")); err != nil {
			t.Fatal(err)
		}
		wantContent(t, fresh, "k", "new")
	})

	t.Run("store kept when the delete is refused", func(t *testing.T) {
		b, _ := newBuckets(t, nil)
		defer b.Close()
		l := mustCreateBucket(t, b, bucket)
		if err := l.Put("k", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		if err := b.DeleteBucket(t.Context(), bucket); !errors.Is(err, common.ErrBucketNotEmpty) {
			t.Fatalf("DeleteBucket() = %v, want ErrBucketNotEmpty", err)
		}
		if mustBucket(t, b, bucket) != l {
			t.Error("the refused delete dropped the store")
		}
		wantContent(t, l, "k", "x")
	})

	t.Run("new store for a replaced directory", func(t *testing.T) {
		b, root := newBuckets(t, nil)
		defer b.Close()
		old := mustCreateBucket(t, b, bucket)
		if err := old.Put("k", strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(root, bucket), filepath.Join(root, "moved")); err != nil {
			t.Skipf("the directory of an open store cannot be renamed here: %v", err)
		}
		fresh := mustCreateBucket(t, b, bucket)
		if fresh == old {
			t.Fatal("the store of the moved directory was returned")
		}
		if exists, err := fresh.Exists(t.Context(), "k"); err != nil || exists {
			t.Errorf("Exists() in the new directory = %v, %v, want no object", exists, err)
		}
		wantContent(t, old, "k", "old")
	})

	t.Run("new store for another encrypter factory", func(t *testing.T) {
		b, root := newBuckets(t, nil)
		defer b.Close()
		plain := mustCreateBucket(t, b, bucket)
		if err := plain.Put("plain", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		b.SetAtRestEncrypterFactory(atRestFactory())
		if err := mustBucket(t, b, bucket).Put("sealed", strings.NewReader("secret")); err != nil {
			t.Fatal(err)
		}
		requireSealed(t, filepath.Join(root, bucket, "sealed"))
		// A call under way on the earlier store can finish.
		wantContent(t, plain, "plain", "x")
	})

	t.Run("new store when a caller closed it", func(t *testing.T) {
		b, _ := newBuckets(t, map[string]string{"lifecycleManagerType": "persistent"})
		defer b.Close()
		mustCreateBucket(t, b, bucket).Close()
		if _, err := mustBucket(t, b, bucket).GetPolicies(); err != nil {
			t.Errorf("GetPolicies() = %v", err)
		}
	})

	t.Run("closed by Close", func(t *testing.T) {
		b, _ := newBuckets(t, nil)
		l := mustCreateBucket(t, b, bucket)
		if err := l.Put("k", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		b.Close()
		b.Close()
		if _, err := l.Get("k"); !errors.Is(err, os.ErrClosed) {
			t.Errorf("Get() after Close = %v, want os.ErrClosed", err)
		}
		wantContent(t, mustBucket(t, b, bucket), "k", "x")
		b.Close()
	})
}

// TestBuckets_PolicySurvivesReopen: a bucket keeps its policies in its own
// directory, and another bucket does not see them.
func TestBuckets_PolicySurvivesReopen(t *testing.T) {
	requireFileLock(t)
	settings := map[string]string{settingBucketRoot: t.TempDir(), "lifecycleManagerType": "persistent"}
	b, err := NewBuckets(settings)
	if err != nil {
		t.Fatal(err)
	}
	addExpiry(t, mustCreateBucket(t, b, "with"), "logs/", time.Hour)
	mustCreateBucket(t, b, "without")
	b.Close()

	b, err = NewBuckets(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	got, err := mustBucket(t, b, "with").GetPolicies()
	if err != nil || len(got) != 1 || got[0].Prefix != "logs/" || got[0].Retention != time.Hour {
		t.Errorf("GetPolicies() = %+v, %v, want the saved policy", got, err)
	}
	if got, err := mustBucket(t, b, "without").GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("GetPolicies() of the other bucket = %+v, %v, want none", got, err)
	}
}
