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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// overlapFixture makes a directory with the directories real and real/bucket,
// the link "link" to real and the link "inner" to real/bucket, and makes it the
// working directory.
func overlapFixture(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "real", "bucket"), 0750); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"link": "real", "inner": filepath.Join("real", "bucket")} {
		if err := os.Symlink(target, filepath.Join(base, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(base)
	return base
}

// configureStore opens a store with buckets.
func configureStore(l *Local, settings map[string]string) error {
	return l.Configure(settings, noCreds)
}

// newBucketManager opens the buckets without the store.
func newBucketManager(_ *Local, settings map[string]string) error {
	_, err := NewBuckets(settings)
	return err
}

// TestConfigure_RefusesOverlapWithBuckets: the store's directory and a bucket
// never hold each other's files, however the settings spell the directories,
// in a store and in a bucket manager of its own. A refused call creates nothing.
func TestConfigure_RefusesOverlapWithBuckets(t *testing.T) {
	for name, dirs := range map[string]struct{ path, bucketRoot string }{
		"same":                           {"real", "real"},
		"same, new":                      {"new", "new"},
		"same, through a link":           {"real", "link"},
		"below":                          {"real", "real/buckets"},
		"far below, new":                 {"new", "new/a/b"},
		"below, through a link":          {"link", "real/buckets"},
		"below, link on the other side":  {"real", "link/buckets"},
		"below, dots after a link":       {"real", "inner/../buckets"},
		"path is a bucket":               {"real/bucket", "real"},
		"path below a bucket":            {"real/bucket/store", "real"},
		"path below a bucket, new":       {"new/bucket/store", "new"},
		"path below a bucket, by a link": {"inner/store", "real"},
	} {
		for form, tt := range map[string]struct {
			absolute bool
			open     func(l *Local, settings map[string]string) error
		}{
			"relative":             {false, configureStore},
			"absolute":             {true, configureStore},
			"NewBuckets, relative": {false, newBucketManager},
			"NewBuckets, absolute": {true, newBucketManager},
		} {
			t.Run(name+"/"+form, func(t *testing.T) {
				base := overlapFixture(t)
				path, bucketRoot := dirs.path, dirs.bucketRoot
				if tt.absolute {
					path, bucketRoot = base+"/"+path, base+"/"+bucketRoot
				}
				l := new(Local)
				err := tt.open(l, map[string]string{"path": path, settingBucketRoot: bucketRoot})
				t.Cleanup(l.Close)
				if !errors.Is(err, common.ErrInvalidArgument) {
					t.Fatalf("opening = %v, want ErrInvalidArgument", err)
				}
				for _, setting := range []string{"path", settingBucketRoot} {
					if !strings.Contains(err.Error(), setting) {
						t.Errorf("error %q does not name the setting %s", err, setting)
					}
				}
				for _, dir := range []string{"new", "real/buckets", "real/bucket/store"} {
					if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("the refused call created %s (stat: %v)", dir, err)
					}
				}
			})
		}
	}
}

// TestConfigure_AcceptsBucketsApart: directories that only look related are
// no overlap.
func TestConfigure_AcceptsBucketsApart(t *testing.T) {
	for name, dirs := range map[string]struct{ path, bucketRoot string }{
		"side by side":               {"data/store", "data/buckets"},
		"one name starts the other":  {"real/a", "real/a-buckets"},
		"path beside the buckets":    {"real/.store", "real"},
		"path in upper case":         {"real/BUCKET", "real"},
		"link in the store, outside": {"real/bucket", "link/buckets"},
	} {
		for form, open := range map[string]func(l *Local, settings map[string]string) error{
			"Configure":  configureStore,
			"NewBuckets": newBucketManager,
		} {
			t.Run(name+"/"+form, func(t *testing.T) {
				overlapFixture(t)
				l := new(Local)
				err := open(l, map[string]string{"path": dirs.path, settingBucketRoot: dirs.bucketRoot})
				t.Cleanup(l.Close)
				if name == "path in upper case" && sameDir("real/BUCKET", "real/bucket") {
					if !errors.Is(err, common.ErrInvalidArgument) {
						t.Fatalf("opening = %v, want ErrInvalidArgument where case is ignored", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("opening = %v", err)
				}
			})
		}
	}
}

// TestPass_WholeStorePolicyLeavesBuckets: a policy that deletes every old
// object of a store takes none out of a bucket the store hands out.
func TestPass_WholeStorePolicyLeavesBuckets(t *testing.T) {
	const key = "logs/a"
	base := t.TempDir()
	parent := new(Local)
	settings := map[string]string{"path": filepath.Join(base, "store"), settingBucketRoot: filepath.Join(base, "buckets")}
	if err := parent.Configure(settings, noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parent.Close)
	if err := parent.CreateBucket(t.Context(), "bucket"); err != nil {
		t.Fatal(err)
	}
	store, err := parent.Bucket(t.Context(), "bucket")
	if err != nil {
		t.Fatal(err)
	}
	bucket := store.(*Local)
	t.Cleanup(bucket.Close)
	putOldObject(t, parent, key)
	putOldObject(t, bucket, key)

	mustAddPolicy(t, parent, common.LifecyclePolicy{ID: "all", Retention: time.Hour, Action: actionDelete})
	parent.processLifecycle(t.Context())
	requireSource(t, parent, key, false)
	requireSource(t, bucket, key, true)
}
