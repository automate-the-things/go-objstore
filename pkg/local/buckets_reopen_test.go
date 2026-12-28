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
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// relink makes the link name lead to target.
func relink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// TestBuckets_ReplacedRootStaysApartFromStore: a bucket root that comes in the
// place of the first one is held against the directory the store has open, as
// the first one was. A refused root is not used, and nothing is made in it.
func TestBuckets_ReplacedRootStaysApartFromStore(t *testing.T) {
	const store = "holder/shop"
	for name, tt := range map[string]struct {
		bucketRoot string // default "buckets"
		replace    func(t *testing.T)
		want       error // nil when the new root is used
	}{
		"by the store": {
			replace: func(t *testing.T) { relink(t, store, "buckets") },
			want:    common.ErrInvalidArgument,
		},
		"by a directory of the store": {
			replace: func(t *testing.T) { relink(t, store+"/logs", "buckets") },
			want:    common.ErrInvalidArgument,
		},
		"by the directory that has the store as a bucket": {
			replace: func(t *testing.T) { relink(t, "holder", "buckets") },
			want:    common.ErrInvalidArgument,
		},
		"by a new directory of the store": {
			bucketRoot: "buckets/deep",
			replace:    func(t *testing.T) { relink(t, store, "buckets") },
			want:       common.ErrInvalidArgument,
		},
		"by the store, whose link leads elsewhere": {
			replace: func(t *testing.T) {
				relink(t, "other", "store")
				relink(t, store, "buckets")
			},
			want: common.ErrInvalidArgument,
		},
		"by the directory the store was moved to": {
			replace: func(t *testing.T) {
				if err := os.Rename(store, "other/shop"); err != nil {
					t.Fatal(err)
				}
				relink(t, "other", "buckets")
			},
			want: common.ErrUnavailable,
		},
		"by a directory apart": {
			replace: func(t *testing.T) { relink(t, "other", "buckets") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			for _, dir := range []string{store + "/logs", "first", "other"} {
				if err := os.MkdirAll(dir, 0750); err != nil {
					t.Fatal(err)
				}
			}
			relink(t, store, "store")
			relink(t, "first", "buckets")
			bucketRoot := tt.bucketRoot
			if bucketRoot == "" {
				bucketRoot = "buckets"
			}
			l := new(Local)
			if err := l.Configure(map[string]string{"path": "store", settingBucketRoot: bucketRoot}, noCreds); err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			ctx := t.Context()
			if err := l.CreateBucket(ctx, "before"); err != nil {
				t.Fatal(err)
			}

			tt.replace(t)
			if err := l.CreateBucket(ctx, "after"); !errors.Is(err, tt.want) {
				t.Errorf("CreateBucket = %v, want %v", err, tt.want)
			}
			if tt.want == nil {
				if _, err := os.Stat("other/after"); err != nil {
					t.Errorf("the bucket is not in the new root: %v", err)
				}
				return
			}
			for _, dir := range []string{
				store + "/after", store + "/deep", store + "/logs/after", "holder/after", "other/after",
			} {
				if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the refused call made %s (stat: %v)", dir, err)
				}
			}
			if tt.bucketRoot != "" {
				return // the refused root does not exist
			}
			if got, err := l.ListBuckets(ctx); !errors.Is(err, tt.want) {
				t.Errorf("ListBuckets = %v, %v, want %v", got, err, tt.want)
			}
			if _, err := l.Bucket(ctx, "shop"); !errors.Is(err, tt.want) {
				t.Errorf("Bucket = %v, want %v", err, tt.want)
			}
			if err := l.DeleteBucket(ctx, "logs"); !errors.Is(err, tt.want) {
				t.Errorf("DeleteBucket = %v, want %v", err, tt.want)
			}

			// The first root is still the one in use when it is back.
			relink(t, "first", "buckets")
			if _, err := l.Bucket(ctx, "before"); err != nil {
				t.Errorf("Bucket in the first root = %v", err)
			}
		})
	}
}

// TestBuckets_HeldRootStaysApartFromStore: the root a manager has open is held
// against the store too, when it comes to lie in the store without being
// replaced, also when the store was made after the manager.
func TestBuckets_HeldRootStaysApartFromStore(t *testing.T) {
	for name, storeFirst := range map[string]bool{"store first": true, "store later": false} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if storeFirst {
				if err := os.Mkdir("store", 0750); err != nil {
					t.Fatal(err)
				}
			}
			b, err := NewBuckets(map[string]string{"path": "store", settingBucketRoot: "buckets"})
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if err := b.CreateBucket(ctx, "before"); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll("store", 0750); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Bucket(ctx, "before"); err != nil {
				t.Fatalf("Bucket beside the store = %v", err)
			}

			if err := os.Rename("buckets", "store/buckets"); err != nil {
				t.Fatal(err)
			}
			relink(t, "store/buckets", "buckets")
			if _, err := b.Bucket(ctx, "before"); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("Bucket = %v, want ErrInvalidArgument", err)
			}
			if err := b.CreateBucket(ctx, "after"); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("CreateBucket = %v, want ErrInvalidArgument", err)
			}
			if _, err := os.Stat("store/buckets/after"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused call made a bucket in the store (stat: %v)", err)
			}
		})
	}
}
