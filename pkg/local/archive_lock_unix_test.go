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
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	oldBody = "old"
	newBody = "new"
)

// mustLockArchive takes the archive lock through l.
func mustLockArchive(t *testing.T, l *Local) (release func()) {
	t.Helper()
	release, err := l.lockArchive(t.Context())
	if err != nil {
		t.Fatalf("lockArchive() = %v", err)
	}
	return release
}

// passCopyName returns the name at the destination of the copy a pass makes
// of key in l, and makes the archive ID when l has none. A direct Archive
// writes to key itself.
func passCopyName(t *testing.T, l *Local, key string) string {
	t.Helper()
	name, err := l.archiveName(key)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

// directCopyName returns the name at the destination of the copy a direct
// Archive makes of key.
func directCopyName(_ *testing.T, _ *Local, key string) string { return key }

// replaceWithOldObject stores newBody under key and makes it two days old, so
// the replacement is expired as well.
func replaceWithOldObject(t *testing.T, l *Local, key string) {
	t.Helper()
	if err := l.Put(key, strings.NewReader(newBody)); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, l.path, key, time.Now().Add(-48*time.Hour))
}

// stopFirstPut makes the first put to destination read its whole body and
// then stop until letGo is called. The copy is stored when that put returns.
func stopFirstPut(t *testing.T, destination *archiveStore) (stopped *gate, letGo func()) {
	t.Helper()
	stopped = newGate()
	letGo = sync.OnceFunc(func() { close(stopped.open) })
	t.Cleanup(letGo)
	// Not a sync.Once: a second put that comes meanwhile must not wait too.
	var later atomic.Bool
	destination.onPut = func(_ string, r io.Reader) (string, error) {
		data, err := io.ReadAll(r)
		if !later.Swap(true) {
			close(stopped.reached)
			<-stopped.open
		}
		return string(data), err
	}
	return stopped, letGo
}

// requirePuts checks how many puts destination was asked for.
func requirePuts(t *testing.T, destination *archiveStore, want int) {
	t.Helper()
	destination.mu.Lock()
	defer destination.mu.Unlock()
	if len(destination.puts) != want {
		t.Errorf("puts at the destination: %v, want %d", destination.puts, want)
	}
}

// requireCopy checks the body destination holds under name.
func requireCopy(t *testing.T, destination *archiveStore, name, want string) {
	t.Helper()
	destination.mu.Lock()
	defer destination.mu.Unlock()
	if got, ok := destination.bodies[name]; !ok || got != want {
		t.Errorf("copy %q = %q (stored: %v), want %q", name, got, ok, want)
	}
}

// requireSlowArchiveKeepsNewerRevision runs archive, a call that archives an
// object through one store, and replaces the object through a second store
// while the destination has not returned from the put. slowCopy names the copy
// the call makes.
func requireSlowArchiveKeepsNewerRevision(t *testing.T, key string,
	slowCopy func(t *testing.T, l *Local, key string) string,
	archive func(l *Local, destination *archiveStore) (wait func())) {
	t.Helper()
	setStoreLockWait(t, 100*time.Millisecond)
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	putOldObject(t, a, key)
	destination := &archiveStore{onGet: func(name, stored string) (io.Reader, error) {
		if stored == "" {
			return nil, fmt.Errorf("%w: %s", common.ErrKeyNotFound, name)
		}
		return strings.NewReader(stored), nil
	}}
	stopped, letGo := stopFirstPut(t, destination)
	mustAddPolicy(t, b, archivePolicy(destination))

	wait := archive(a, destination)
	stopped.await(t)
	replaceWithOldObject(t, b, key)
	b.processLifecycle(t.Context())
	requirePuts(t, destination, 1)
	requireSource(t, b, key, true)
	wantContent(t, b, key, newBody)

	letGo()
	wait()
	requireCopy(t, destination, slowCopy(t, a, key), oldBody)
	requireSource(t, b, key, true)
	wantContent(t, b, key, newBody)

	b.processLifecycle(t.Context())
	requirePuts(t, destination, 2)
	requireCopy(t, destination, passCopyName(t, b, key), newBody)
	requireSource(t, b, key, false)
}

// TestLifecycle_TwoStores_SlowArchiveKeepsNewerRevision: a put that ends late
// does not overwrite the copy of a newer revision, because no pass copies that
// revision, or removes it, before the put has returned.
func TestLifecycle_TwoStores_SlowArchiveKeepsNewerRevision(t *testing.T) {
	const key = "logs/a"
	requireSlowArchiveKeepsNewerRevision(t, key, passCopyName,
		func(l *Local, destination *archiveStore) func() {
			mustAddPolicy(t, l, archivePolicy(destination))
			return passInBackground(t.Context(), t, l)
		})
}

// TestArchive_DirectCallIsOrdered: a direct Archive takes its turn with the
// passes. It copies without the lock only when it can never have it: on a platform
// that has none, or in a store it may only read.
func TestArchive_DirectCallIsOrdered(t *testing.T) {
	const key = "logs/a"
	t.Run("slow", func(t *testing.T) {
		requireSlowArchiveKeepsNewerRevision(t, key, directCopyName,
			func(l *Local, destination *archiveStore) func() {
				done := make(chan error, 1)
				go func() { done <- l.Archive(key, destination) }()
				return func() {
					t.Helper()
					select {
					case err := <-done:
						if err != nil {
							t.Errorf("Archive() = %v", err)
						}
					case <-time.After(signalTimeout):
						t.Fatal("Archive did not return")
					}
				}
			})
	})

	for name, tc := range map[string]struct {
		lockErr error
		copied  bool
	}{
		"no lock on the platform": {common.ErrNotSupported, true},
		"no permission":           {os.ErrPermission, true},
		"read-only file system":   {syscall.EROFS, true},
		"another error":           {syscall.EIO, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldObject(t, l, key)
			old := lockArchiveFile
			t.Cleanup(func() { lockArchiveFile = old })
			lockArchiveFile = func(*Local, context.Context) (func(), error) {
				return nil, fmt.Errorf("the archive lock: %w", tc.lockErr)
			}
			destination := &archiveStore{}
			err := l.Archive(key, destination)
			if tc.copied {
				if err != nil {
					t.Errorf("Archive() = %v", err)
				}
				requireCopy(t, destination, key, oldBody)
			} else {
				if !errors.Is(err, tc.lockErr) {
					t.Errorf("Archive() = %v, want %v", err, tc.lockErr)
				}
				requirePuts(t, destination, 0)
			}
			requireSource(t, l, key, true)
		})
	}
}

// orderedPolicies is a manager that returns its policies in a fixed order.
type orderedPolicies struct {
	common.LifecycleManager
	order []common.LifecyclePolicy
}

func (o *orderedPolicies) GetPolicies() ([]common.LifecyclePolicy, error) { return o.order, nil }

// TestArchiveLock_OnlyArchivesWait: while another store archives, a pass and a
// single archive give up after one wait and copy nothing. Every other call
// goes on at once.
func TestArchiveLock_OnlyArchivesWait(t *testing.T) {
	// A call that does not wait stays far below longWait on a busy machine too.
	const longWait, shortWait = 30 * time.Second, 500 * time.Millisecond
	setStoreLockWait(t, longWait)
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	ctx := t.Context()
	const first, second, later, expired = "logs/a", "logs/b", "more/a", "tmp/a"
	for _, key := range []string{first, second, later, expired, "read"} {
		putOldObject(t, a, key)
	}

	// Each call is prepared before the lock is taken, as a multipart upload
	// has steps before its completion.
	calls := map[string]func(context.Context) error{
		"GetWithContext": func(ctx context.Context) error {
			body, err := a.GetWithContext(ctx, "read")
			if err != nil {
				return err
			}
			return body.Close()
		},
	}
	for _, p := range publishers {
		key := "new/" + p.name
		if p.stored {
			if err := a.Put(key, strings.NewReader(newBody)); err != nil {
				t.Fatal(err)
			}
		}
		calls[p.name] = p.prepare(t, a, key)
	}
	for name, remove := range map[string]func(ctx context.Context, key string) error{
		"DeleteWithContext": a.DeleteWithContext,
		"DeleteIfUnmodified": func(ctx context.Context, key string) error {
			return a.DeleteIfUnmodified(ctx, key, ageOf(t, a, key))
		},
	} {
		key := "removed/" + name
		putOldObject(t, a, key)
		calls[name] = func(ctx context.Context) error { return remove(ctx, key) }
	}

	release := sync.OnceFunc(mustLockArchive(t, b))
	defer release()
	for name, call := range calls {
		start := time.Now()
		// The first failure ends the test, since each one takes longWait.
		if err := call(ctx); err != nil {
			t.Fatalf("%s beside an archive = %v", name, err)
		}
		if took := time.Since(start); took >= storeLockWait {
			t.Fatalf("%s waited %v for an archive", name, took)
		}
	}

	// requireOneWait checks that call waited for the lock once. It counts the
	// waits, since the time call takes has no upper limit on a busy machine.
	setStoreLockWait(t, shortWait)
	waits := 0
	oldLock := lockArchiveFile
	t.Cleanup(func() { lockArchiveFile = oldLock })
	lockArchiveFile = func(l *Local, ctx context.Context) (func(), error) {
		waits++
		return oldLock(l, ctx)
	}
	requireOneWait := func(name string, call func()) {
		t.Helper()
		waits = 0
		start := time.Now()
		call()
		if took := time.Since(start); waits != 1 || took < storeLockWait {
			t.Errorf("%s waited %d times in %v, want one wait of %v", name, waits, took, storeLockWait)
		}
	}
	destination := &archiveStore{}
	policies := &orderedPolicies{LifecycleManager: NewLifecycleManager(), order: []common.LifecyclePolicy{
		archivePolicy(destination),
		{ID: "archive-more", Prefix: "more/", Retention: time.Hour, Action: actionArchive, Destination: destination},
		{ID: "expire-tmp", Prefix: "tmp/", Retention: time.Hour, Action: actionDelete},
	}}
	logged := newPassRecorder()
	a.SetLogger(logged)
	requireOneWait("the pass", func() { a.applyLifecycle(ctx, policies) })
	if len(logged.errors) != 1 || logged.errors[0][fieldKey] != first {
		t.Errorf("logged errors = %v, want one for %s", logged.errors, first)
	}
	if len(logged.warnings) != 0 {
		t.Errorf("logged warnings = %v, want none", logged.warnings)
	}
	for _, key := range []string{first, second, later} {
		requireSource(t, a, key, true)
	}
	requireSource(t, a, expired, false)

	judged := ageOf(t, a, first)
	for name, archive := range map[string]func() error{
		"ArchiveIfUnmodified": func() error { return a.ArchiveIfUnmodified(ctx, first, judged, destination) },
		"Archive":             func() error { return a.Archive(first, destination) },
	} {
		requireOneWait(name, func() {
			if err := archive(); !errors.Is(err, common.ErrUnavailable) {
				t.Errorf("%s = %v, want ErrUnavailable", name, err)
			}
		})
	}
	setStoreLockWait(t, longWait)
	cancelled, cancel := context.WithTimeout(ctx, shortWait/10)
	defer cancel()
	start := time.Now()
	if err := a.ArchiveIfUnmodified(cancelled, first, judged, destination); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ArchiveIfUnmodified with an ended context = %v, want its error", err)
	}
	if took := time.Since(start); took >= storeLockWait {
		t.Errorf("ArchiveIfUnmodified waited %v after its context had ended", took)
	}
	requirePuts(t, destination, 0)

	release()
	a.applyLifecycle(ctx, policies)
	for _, key := range []string{first, second, later} {
		requireCopy(t, destination, passCopyName(t, a, key), oldBody)
		requireSource(t, a, key, false)
	}
}

// startArchive starts a process that runs a pass over the store in dir, which
// archives to a store in destination.
func startArchive(t *testing.T, stop, dir, destination string) *helperProcess {
	t.Helper()
	return startHelper(t, roleArchive, stop, dir, "", helperDestination+"="+destination)
}

// TestLifecycle_TwoProcesses_SlowArchiveKeepsNewerRevision: while one process
// copies an object, the pass of another one leaves its replacement alone. The
// replacement is in the store or at the destination at every step.
func TestLifecycle_TwoProcesses_SlowArchiveKeepsNewerRevision(t *testing.T) {
	const key = "logs/a"
	dir, destinationDir := t.TempDir(), t.TempDir()
	l := openStores(t, dir, 1)[0]
	destination := openStores(t, destinationDir, 1)[0]
	putOldObject(t, l, key)

	slow := startArchive(t, stopAfterArchiveOpen, dir, destinationDir)
	awaitSignal(t, slow.signals, "stopped")
	replaceWithOldObject(t, l, key)
	startArchive(t, stopLockBusy, dir, destinationDir).finish(t)
	requireNoKeys(t, destination)
	requireSource(t, l, key, true)
	wantContent(t, l, key, newBody)

	sendSignal(t, slow.signals, "go")
	slow.finish(t)
	wantContent(t, destination, passCopyName(t, l, key), oldBody)
	requireSource(t, l, key, true)
	wantContent(t, l, key, newBody)

	startArchive(t, "", dir, destinationDir).finish(t)
	wantContent(t, destination, passCopyName(t, l, key), newBody)
	requireSource(t, l, key, false)
	requireNoTempFiles(t, dir)
	requireNoTempFiles(t, destinationDir)
}

// TestArchiveLock_ReleasedWhenHolderIsKilled: the archive lock does not
// outlive the process that held it, and its file means nothing by itself.
func TestArchiveLock_ReleasedWhenHolderIsKilled(t *testing.T) {
	const key = "logs/a"
	dir, destinationDir := t.TempDir(), t.TempDir()
	l := openStores(t, dir, 1)[0]
	destination := openStores(t, destinationDir, 1)[0]
	putOldObject(t, l, key)

	holder := startArchive(t, stopAfterArchiveOpen, dir, destinationDir)
	awaitSignal(t, holder.signals, "stopped")
	short, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if release, err := l.lockArchive(short); err == nil {
		release()
		t.Error("the archive lock was granted while another process held it")
	}
	if err := holder.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-holder.done
	requireNoKeys(t, destination)

	mustAddPolicy(t, l, archivePolicy(destination))
	start := time.Now()
	l.processLifecycle(t.Context())
	if took := time.Since(start); took >= storeLockWait {
		t.Errorf("the pass took %v after the holder was killed", took)
	}
	wantContent(t, destination, passCopyName(t, l, key), oldBody)
	requireSource(t, l, key, false)
	if _, err := os.Stat(filepath.Join(dir, archiveLockName)); err != nil {
		t.Errorf("lock file: %v", err)
	}
	requireNoKeys(t, l)
}
