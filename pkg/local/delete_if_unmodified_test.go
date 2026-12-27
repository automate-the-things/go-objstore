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
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var _ common.ConditionalDeleter = (*Local)(nil)

// TestLocal_DeleteIfUnmodified deletes only the revision the caller saw.
// requireFileLock skips t where the platform has no advisory lock between
// processes: nothing is deleted or archived there.
func requireFileLock(t *testing.T) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "probe.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	_, err = tryLockFile(file, true)
	if errors.Is(err, common.ErrNotSupported) {
		t.Skipf("needs the lock between processes: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// withoutFileLock makes the store lock and the archive lock answer as they do
// on a platform without the lock, until t ends.
func withoutFileLock(t *testing.T) {
	t.Helper()
	oldStore, oldArchive := lockStoreFile, lockArchiveFile
	t.Cleanup(func() { lockStoreFile, lockArchiveFile = oldStore, oldArchive })
	noLock := fmt.Errorf("%w: no lock in this test", common.ErrNotSupported)
	lockStoreFile = func(*Local, context.Context, bool) (func(), error) { return nil, noLock }
	lockArchiveFile = func(*Local, context.Context) (func(), error) { return nil, noLock }
}

// ageOf returns the LastModified that a listing gives key, as a lifecycle pass
// reads it.
func ageOf(t *testing.T, l *Local, key string) time.Time {
	t.Helper()
	page, err := l.ListWithOptions(t.Context(), &common.ListOptions{Prefix: key})
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range page.Objects {
		if object.Key == key {
			return object.Metadata.LastModified
		}
	}
	t.Fatalf("the listing does not show %s", key)
	return time.Time{}
}

// TestLocal_DeleteIfUnmodifiedWithoutLock keeps the object: without the lock
// nobody can tell whether another process is replacing it.
func TestLocal_DeleteIfUnmodifiedWithoutLock(t *testing.T) {
	withoutFileLock(t)
	l := newConfigured(t, t.TempDir())
	defer l.Close()
	if err := l.Put("a", bytes.NewBufferString("x")); err != nil {
		t.Fatal(err)
	}

	if err := l.DeleteIfUnmodified(t.Context(), "a", ageOf(t, l, "a")); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("DeleteIfUnmodified() = %v, want ErrNotSupported", err)
	}
	wantContent(t, l, "a", "x")
}

func TestLocal_DeleteIfUnmodified(t *testing.T) {
	requireFileLock(t)
	l := new(Local)
	if err := l.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx := context.Background()
	if err := l.Put("a", bytes.NewBufferString("x")); err != nil {
		t.Fatal(err)
	}
	if err := l.UpdateMetadata(ctx, "a", &common.Metadata{}); err != nil {
		t.Fatal(err)
	}
	seen, err := l.GetMetadata(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}

	if err := l.DeleteIfUnmodified(ctx, "a", seen.LastModified.Add(-time.Second)); !errors.Is(err, common.ErrObjectChanged) {
		t.Fatalf("stale revision: err = %v, want ErrObjectChanged", err)
	}
	if ok, _ := l.Exists(ctx, "a"); !ok {
		t.Fatal("a stale-revision delete removed the object")
	}
	if err := l.DeleteIfUnmodified(ctx, "a", seen.LastModified); err != nil {
		t.Fatalf("current revision: %v", err)
	}
	if err := l.DeleteIfUnmodified(ctx, "a", seen.LastModified); !errors.Is(err, common.ErrKeyNotFound) {
		t.Fatalf("gone: err = %v, want ErrKeyNotFound", err)
	}
	if err := l.DeleteIfUnmodified(ctx, "", time.Time{}); err == nil {
		t.Fatal("empty key accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.DeleteIfUnmodified(cancelled, "b", time.Time{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: err = %v", err)
	}
}
