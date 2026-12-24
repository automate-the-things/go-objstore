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
	// usedBucket returns the store of a bucket that was written to and
	// emptied.
	usedBucket := func(name string) *Local {
		if err := b.CreateBucket(ctx, name); err != nil {
			t.Fatal(err)
		}
		st, err := b.Bucket(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		l := st.(*Local)
		t.Cleanup(l.Close)
		if err := l.Put("a/b", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		if err := l.Delete("a/b"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, name, common.StoreLockName)); err != nil {
			t.Fatalf("lock file of a used bucket: %v", err)
		}
		return l
	}

	usedBucket("emptied")
	if err := b.DeleteBucket(ctx, "emptied"); err != nil {
		t.Errorf("DeleteBucket(emptied) = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "emptied")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("directory of the deleted bucket: %v, want none", err)
	}

	release := mustLockStore(t, usedBucket("in-use"), false)
	if err := b.DeleteBucket(ctx, "in-use"); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("DeleteBucket(in-use) = %v, want ErrUnavailable", err)
	}
	if _, err := os.Stat(filepath.Join(root, "in-use", common.StoreLockName)); err != nil {
		t.Errorf("lock file of the bucket in use: %v", err)
	}
	release()

	// A store that waited for a lock file that was removed meanwhile locks
	// the one that has the name afterwards.
	dir := t.TempDir()
	stores := openStores(t, dir, 3)
	holder := mustLockStore(t, stores[0], true)
	type result struct {
		release func()
		err     error
	}
	granted := make(chan result, 1)
	go func() {
		release, err := stores[1].lockStore(ctx, true)
		granted <- result{release, err}
	}()
	time.Sleep(50 * time.Millisecond)
	if err := os.Remove(filepath.Join(dir, common.StoreLockName)); err != nil {
		t.Fatal(err)
	}
	holder()
	got := <-granted
	if got.err != nil {
		t.Fatal(got.err)
	}
	requireStoreLock(t, stores[2], true, false)
	got.release()
	requireStoreLock(t, stores[2], true, true)
}
