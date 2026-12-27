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
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLifecycle_NoStoreLockDeletesNothing: without the lock nobody can tell
// whether another process is replacing the object, so nothing is deleted or
// archived, while writers go on.
func TestLifecycle_NoStoreLockDeletesNothing(t *testing.T) {
	old := lockStoreFile
	lockStoreFile = func(*Local, context.Context, bool) (func(), error) {
		return nil, fmt.Errorf("%w: no lock in this test", common.ErrNotSupported)
	}
	t.Cleanup(func() { lockStoreFile = old })

	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, "logs/a")
	putOldObject(t, l, "logs/b")
	listed, err := l.ObservedMetadata(t.Context(), "logs/a")
	if err != nil {
		t.Fatal(err)
	}
	second := expirePolicy
	second.ID = "expire-logs-again"
	destination := &archiveStore{}
	for _, policy := range []common.LifecyclePolicy{expirePolicy, second, archivePolicy(destination)} {
		if err := l.AddPolicy(policy); err != nil {
			t.Fatal(err)
		}
	}
	logged := &errorRecorder{NoOpLogger: adapters.NewNoOpLogger().(*adapters.NoOpLogger)}
	l.SetLogger(logged)

	l.processLifecycle(t.Context())
	if len(logged.keys) != 1 {
		t.Errorf("logged keys = %v, want one line for the pass", logged.keys)
	}
	if err := l.DeleteIfUnmodified(t.Context(), "logs/a", listed.LastModified); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("DeleteIfUnmodified() = %v, want ErrNotSupported", err)
	}
	if err := l.ArchiveIfUnmodified(t.Context(), "logs/a", listed.LastModified, destination); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("ArchiveIfUnmodified() = %v, want ErrNotSupported", err)
	}
	if len(destination.puts) != 0 {
		t.Errorf("Put for %v, want no copy", destination.puts)
	}
	wantContent(t, l, "logs/a", "old")
	wantContent(t, l, "logs/b", "old")

	if err := l.Put("logs/a", strings.NewReader("new")); err != nil {
		t.Errorf("Put() = %v", err)
	}
	wantContent(t, l, "logs/a", "new")
}

func TestBuckets_DeleteBucketRemovesStoreLockFile(t *testing.T) {
	root := t.TempDir()
	b, err := NewBuckets(map[string]string{"bucketRoot": root})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ownFiles := []string{common.StoreLockName, archiveLockName, archiveIDName, publishLockOf("a/b")}
	requireOwnFiles := func(t *testing.T, bucket string) {
		t.Helper()
		for _, name := range ownFiles {
			if _, err := os.Stat(filepath.Join(root, bucket, name)); err != nil {
				t.Fatalf("file of the store in the bucket: %v", err)
			}
		}
	}
	// usedBucket returns the store of a bucket that was written to, archived
	// from and emptied.
	usedBucket := func(t *testing.T, name string) *Local {
		t.Helper()
		if err := b.CreateBucket(ctx, name); err != nil {
			t.Fatal(err)
		}
		st, err := b.Bucket(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		l := st.(*Local)
		t.Cleanup(l.Close)
		const key = "a/b"
		if err := l.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		if err := l.ArchiveIfUnmodified(ctx, key, ageOf(t, l, key), &archiveStore{}); err != nil {
			t.Fatal(err)
		}
		requireOwnFiles(t, name)
		return l
	}
	requireDeleted := func(t *testing.T, name string) {
		t.Helper()
		if err := b.DeleteBucket(ctx, name); err != nil {
			t.Errorf("DeleteBucket(%s) = %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("directory of the deleted bucket: %v, want none", err)
		}
	}

	t.Run("emptied", func(t *testing.T) {
		usedBucket(t, "emptied")
		requireDeleted(t, "emptied")
	})

	t.Run("not empty", func(t *testing.T) {
		const bucket = "not-empty"
		if err := usedBucket(t, bucket).Put("kept", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		if err := b.DeleteBucket(ctx, bucket); !errors.Is(err, common.ErrBucketNotEmpty) {
			t.Errorf("DeleteBucket(%s) = %v, want ErrBucketNotEmpty", bucket, err)
		}
		requireOwnFiles(t, bucket)
	})

	for bucket, lock := range map[string]func(*testing.T, *Local) (release func()){
		"publishing": func(t *testing.T, l *Local) func() {
			t.Helper()
			return mustLockStore(t, l, false)
		},
		"archiving": mustLockArchive,
	} {
		t.Run(bucket, func(t *testing.T) {
			release := lock(t, usedBucket(t, bucket))
			if err := b.DeleteBucket(ctx, bucket); !errors.Is(err, common.ErrUnavailable) {
				t.Errorf("DeleteBucket(%s) = %v, want ErrUnavailable", bucket, err)
			}
			requireOwnFiles(t, bucket)
			release()
			requireDeleted(t, bucket)
		})
	}
}

// TestStoreLock_WaiterLocksTheNewFile: a store that waited for a lock file
// that was removed meanwhile locks the one that has the name afterwards.
func TestStoreLock_WaiterLocksTheNewFile(t *testing.T) {
	for name, lock := range map[string]func(*Local, context.Context) (release func(), err error){
		common.StoreLockName: func(l *Local, ctx context.Context) (func(), error) { return l.lockStore(ctx, true) },
		archiveLockName:      (*Local).lockArchive,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stores := openStores(t, dir, 3)
			holder, err := lock(stores[0], t.Context())
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				release func()
				err     error
			}
			granted := make(chan result, 1)
			go func() {
				release, err := lock(stores[1], t.Context())
				granted <- result{release, err}
			}()
			time.Sleep(50 * time.Millisecond)
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			holder()
			got := <-granted
			if got.err != nil {
				t.Fatal(got.err)
			}

			short, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			if release, err := lock(stores[2], short); err == nil {
				release()
				t.Error("a third store got the lock the second one holds")
			}
			got.release()
			release, err := lock(stores[2], t.Context())
			if err != nil {
				t.Fatalf("the lock after its release: %v", err)
			}
			release()
		})
	}
}

// formerLockName is an ordinary key: a store may hold an object or a
// directory of that name.
const formerLockName = ".objstore.lock"

func TestStoreLock_LeavesOrdinaryKeysAlone(t *testing.T) {
	for _, key := range []string{formerLockName, formerLockName + "/obj"} {
		t.Run(key, func(t *testing.T) {
			// The object is there before the store opens.
			dir := t.TempDir()
			file := filepath.Join(dir, filepath.FromSlash(key))
			if err := os.MkdirAll(filepath.Dir(file), 0750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("before"), 0600); err != nil {
				t.Fatal(err)
			}
			l := openStores(t, dir, 1)[0]
			wantContent(t, l, key, "before")

			if err := l.Put("other", strings.NewReader("x")); err != nil {
				t.Errorf("Put(other) = %v", err)
			}
			keys, err := l.List("")
			if err != nil {
				t.Fatal(err)
			}
			if len(keys) != 2 || keys[0] != key || keys[1] != "other" {
				t.Errorf("List() = %v, want %q and \"other\"", keys, key)
			}
			if err := l.Put(key, strings.NewReader("after")); err != nil {
				t.Errorf("Put(%q) = %v", key, err)
			}
			wantContent(t, l, key, "after")
			if err := l.Delete(key); err != nil {
				t.Errorf("Delete(%q) = %v", key, err)
			}
			if _, err := l.Get(key); !errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("Get(%q) after Delete = %v, want ErrKeyNotFound", key, err)
			}
		})
	}
}

func TestBuckets_DeleteBucketKeepsObjectNamedLikeALock(t *testing.T) {
	root := t.TempDir()
	b, err := NewBuckets(map[string]string{"bucketRoot": root})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := b.CreateBucket(ctx, "used"); err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(root, "used", formerLockName)
	if err := os.WriteFile(object, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBucket(ctx, "used"); !errors.Is(err, common.ErrBucketNotEmpty) {
		t.Errorf("DeleteBucket() = %v, want ErrBucketNotEmpty", err)
	}
	if got, err := os.ReadFile(object); err != nil || string(got) != "payload" {
		t.Errorf("object after DeleteBucket = %q, %v, want it unchanged", got, err)
	}
}
