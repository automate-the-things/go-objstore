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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// openStores returns n stores on one directory. They share no lock inside the
// process, as stores in different processes do not.
func openStores(t *testing.T, dir string, n int) []*Local {
	t.Helper()
	stores := make([]*Local, n)
	for i := range stores {
		l := new(Local)
		if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		stores[i] = l
	}
	return stores
}

// setStoreLockWait shortens the bound on the wait for the store lock.
func setStoreLockWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := storeLockWait
	storeLockWait = d
	t.Cleanup(func() { storeLockWait = old })
}

// mustLockStore takes the store lock through l.
func mustLockStore(t *testing.T, l *Local, exclusive bool) (release func()) {
	t.Helper()
	release, err := l.lockStore(t.Context(), exclusive)
	if err != nil {
		t.Fatalf("lockStore(exclusive=%v) = %v", exclusive, err)
	}
	return release
}

// requireStoreLock makes one attempt to take the store lock through l and
// checks whether it was granted.
func requireStoreLock(t *testing.T, l *Local, exclusive, want bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	if want {
		cancel()
		ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	}
	defer cancel()
	release, err := l.lockStore(ctx, exclusive)
	if err == nil {
		release()
	}
	if granted := err == nil; granted != want {
		t.Errorf("lockStore(exclusive=%v) = %v, want granted=%v", exclusive, err, want)
	}
}

func TestStoreLock_SharedAndExclusive(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]

	// Shared goes with shared, in one store and across two.
	first := mustLockStore(t, a, false)
	second := mustLockStore(t, a, false)
	requireStoreLock(t, b, false, true)
	requireStoreLock(t, b, true, false)

	// Two holders in one store release independently.
	first()
	requireStoreLock(t, b, true, false)
	second()
	requireStoreLock(t, b, true, true)

	// Exclusive keeps out both kinds, in its own store as well.
	exclusive := mustLockStore(t, a, true)
	for _, l := range stores {
		requireStoreLock(t, l, false, false)
		requireStoreLock(t, l, true, false)
	}

	// A waiting call gets the lock once it is released.
	granted := make(chan error, 1)
	go func() {
		release, err := b.lockStore(t.Context(), true)
		if err == nil {
			release()
		}
		granted <- err
	}()
	time.Sleep(20 * time.Millisecond)
	exclusive()
	if err := <-granted; err != nil {
		t.Errorf("lockStore after the release = %v", err)
	}

	// The wait is bounded.
	setStoreLockWait(t, 20*time.Millisecond)
	defer mustLockStore(t, a, false)()
	if _, err := b.lockStore(t.Context(), true); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("lockStore past the wait = %v, want ErrUnavailable", err)
	}
}

func TestStoreLock_NameIsReserved(t *testing.T) {
	for _, tc := range []struct {
		name string
		lock func(*testing.T, *Local) (release func())
	}{
		{common.StoreLockName, func(t *testing.T, l *Local) func() {
			t.Helper()
			return mustLockStore(t, l, true)
		}},
		{archiveLockName, mustLockArchive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			l := openStores(t, dir, 1)[0]
			tc.lock(t, l)()
			info, err := os.Stat(filepath.Join(dir, tc.name))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0600 {
				t.Errorf("mode of the lock file = %v, want 0600", info.Mode().Perm())
			}

			ctx, key := t.Context(), tc.name
			calls := map[string]func() error{
				"Put":            func() error { return l.Put(key, bytes.NewBufferString("x")) },
				"Get":            func() error { _, err := l.Get(key); return err },
				"Delete":         func() error { return l.Delete(key) },
				"GetMetadata":    func() error { _, err := l.GetMetadata(ctx, key); return err },
				"UpdateMetadata": func() error { return l.UpdateMetadata(ctx, key, &common.Metadata{}) },
			}
			for name, call := range calls {
				if err := call(); !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("%s(%q) = %v, want ErrInvalidArgument", name, key, err)
				}
			}

			requireNoKeys(t, l)
		})
	}
}

// requireNoKeys checks that neither listing shows a key.
func requireNoKeys(t *testing.T, l *Local) {
	t.Helper()
	keys, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Errorf("List() = %v, want nothing", keys)
	}
	page, err := l.ListWithOptions(t.Context(), &common.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 0 {
		t.Errorf("ListWithOptions() shows %d objects, want none", len(page.Objects))
	}
}

// expirePolicy deletes objects under logs/ that are older than an hour.
var expirePolicy = common.LifecyclePolicy{ID: "expire-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}

// putOldObject stores "old" under key and makes it two days old.
func putOldObject(t *testing.T, l *Local, key string) {
	t.Helper()
	if err := l.Put(key, strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, l.path, key, time.Now().Add(-48*time.Hour))
}

// wantNewObject checks that key holds the body and the metadata newWriter
// calls store.
func wantNewObject(t *testing.T, l *Local, key string) {
	t.Helper()
	wantContent(t, l, key, "new")
	md, err := l.GetMetadata(t.Context(), key)
	if err != nil {
		t.Fatalf("GetMetadata(%s) = %v", key, err)
	}
	if md.ContentType != newContentType {
		t.Errorf("content type of %s = %q, want %q", key, md.ContentType, newContentType)
	}
}

const newContentType = "text/new"

// requireNoTempFiles checks that no write left a temporary file below dir.
func requireNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), tmpFilePrefix) &&
			!slices.Contains([]string{common.StoreLockName, archiveLockName, archiveIDName}, d.Name()) {
			t.Errorf("temporary file left: %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// signalTimeout bounds every wait of one test process for another.
const signalTimeout = 30 * time.Second

// sendSignal tells the other process that name happened.
func sendSignal(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

// awaitSignal waits until the other process has sent name.
func awaitSignal(t *testing.T, dir, name string) {
	t.Helper()
	for deadline := time.Now().Add(signalTimeout); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return
		}
	}
	t.Fatalf("no signal %q from the other process", name)
}

// Environment of TestStoreLockHelperProcess.
const (
	helperRole    = "OBJSTORE_TEST_LOCK_ROLE"
	helperStop    = "OBJSTORE_TEST_LOCK_STOP"
	helperStore   = "OBJSTORE_TEST_LOCK_STORE"
	helperSignals = "OBJSTORE_TEST_LOCK_SIGNALS"
	helperKey     = "OBJSTORE_TEST_LOCK_KEY"

	// helperDestination names the directory of the store that role archive
	// archives to.
	helperDestination = "OBJSTORE_TEST_LOCK_DESTINATION"
)

// Role archive runs one scheduled pass with archivePolicy. At stop
// stopAfterArchiveOpen it holds the archive lock. At stop stopLockBusy it must
// find that lock held, and end after one wait of helperBusyWait.
const (
	roleArchive          = "archive"
	stopAfterArchiveOpen = "afterArchiveOpen"
	stopLockBusy         = "lockBusy"

	helperBusyWait = 500 * time.Millisecond
)

// TestStoreLockHelperProcess is the second process of the tests below. It
// does nothing in a normal test run. At its stop it signals "stopped" and
// waits for "go".
func TestStoreLockHelperProcess(t *testing.T) {
	role := os.Getenv(helperRole)
	if role == "" {
		t.Skip("runs only as a child of the two-process tests")
	}
	signals, key := os.Getenv(helperSignals), os.Getenv(helperKey)
	l := openStores(t, os.Getenv(helperStore), 1)[0]
	var once sync.Once
	stop := func(string) {
		once.Do(func() {
			sendSignal(t, signals, "stopped")
			awaitSignal(t, signals, "go")
		})
	}

	switch role {
	case "expire":
		switch os.Getenv(helperStop) {
		case "underStoreLock":
			l.underStoreLock = stop
		case "afterJudge":
			l.afterJudge = stop
		}
		if err := l.AddPolicy(expirePolicy); err != nil {
			t.Fatal(err)
		}
		l.processLifecycle(t.Context())
	case "put":
		var body io.Reader = strings.NewReader("new")
		if os.Getenv(helperStop) == "body" {
			body = &pausingReader{parts: []string{"n", "ew"}, pause: func() { stop("") }}
		}
		l.afterStage = func(string) { sendSignal(t, signals, "staged") }
		if err := l.PutWithMetadata(t.Context(), key, body, &common.Metadata{ContentType: newContentType}); err != nil {
			t.Fatal(err)
		}
	case roleArchive:
		busy := os.Getenv(helperStop) == stopLockBusy
		if busy {
			setStoreLockWait(t, helperBusyWait)
		}
		if os.Getenv(helperStop) == stopAfterArchiveOpen {
			l.afterArchiveOpen = stop
		}
		mustAddPolicy(t, l, archivePolicy(openStores(t, os.Getenv(helperDestination), 1)[0]))
		start := time.Now()
		l.processLifecycle(t.Context())
		if took := time.Since(start); busy && (took < helperBusyWait || took >= 2*helperBusyWait) {
			t.Errorf("the pass took %v, want one wait of %v", took, helperBusyWait)
		}
	case "hold":
		defer mustLockStore(t, l, true)()
		stop("")
	default:
		t.Fatalf("unknown role %q", role)
	}
}

// pausingReader returns its parts one by one and calls pause between the
// first and the second.
type pausingReader struct {
	parts []string
	pause func()
	reads int
}

func (r *pausingReader) Read(p []byte) (int, error) {
	if r.reads == len(r.parts) {
		return 0, io.EOF
	}
	if r.reads == 1 {
		r.pause()
	}
	n := copy(p, r.parts[r.reads])
	r.reads++
	return n, nil
}

// helperProcess is a running TestStoreLockHelperProcess.
type helperProcess struct {
	cmd     *exec.Cmd
	out     bytes.Buffer
	signals string
	done    chan error
}

// startHelper starts the helper process in role. env holds further variables
// for it, each as "name=value".
func startHelper(t *testing.T, role, stop, dir, key string, env ...string) *helperProcess {
	t.Helper()
	h := &helperProcess{signals: t.TempDir(), done: make(chan error, 1)}
	h.cmd = exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStoreLockHelperProcess$", "-test.v")
	h.cmd.Env = append(os.Environ(), helperRole+"="+role, helperStop+"="+stop,
		helperStore+"="+dir, helperSignals+"="+h.signals, helperKey+"="+key)
	h.cmd.Env = append(h.cmd.Env, env...)
	h.cmd.Stdout, h.cmd.Stderr = &h.out, &h.out
	if err := h.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { h.done <- h.cmd.Wait() }()
	return h
}

// finish waits for the process to end well and returns its output.
func (h *helperProcess) finish(t *testing.T) string {
	t.Helper()
	select {
	case err := <-h.done:
		if err != nil {
			t.Fatalf("helper process: %v\n%s", err, h.out.String())
		}
	case <-time.After(signalTimeout):
		t.Fatal("the helper process did not end")
	}
	return h.out.String()
}

// TestLifecycle_TwoProcesses_PutWaitsForExpiry: a put that comes while another
// process deletes the old object under its key lands after the delete.
func TestLifecycle_TwoProcesses_PutWaitsForExpiry(t *testing.T) {
	dir, key := t.TempDir(), "logs/a"
	l := openStores(t, dir, 1)[0]
	putOldObject(t, l, key)

	expiry := startHelper(t, "expire", "underStoreLock", dir, key)
	awaitSignal(t, expiry.signals, "stopped")
	writer := startHelper(t, "put", "", dir, key)
	awaitSignal(t, writer.signals, "staged")
	select {
	case err := <-writer.done:
		t.Fatalf("the put returned (%v) while another process expired the object\n%s", err, writer.out.String())
	case <-time.After(200 * time.Millisecond):
	}
	wantContent(t, l, key, "old")

	sendSignal(t, expiry.signals, "go")
	if out := expiry.finish(t); !strings.Contains(out, "DELETE '"+key+"'") {
		t.Errorf("the pass did not delete the old object:\n%s", out)
	}
	writer.finish(t)
	wantNewObject(t, l, key)
}

// TestLifecycle_TwoProcesses_PutAfterJudgementSurvives: an object replaced by
// another process after the pass judged the old one is kept.
func TestLifecycle_TwoProcesses_PutAfterJudgementSurvives(t *testing.T) {
	dir, key := t.TempDir(), "logs/a"
	l := openStores(t, dir, 1)[0]
	putOldObject(t, l, key)

	expiry := startHelper(t, "expire", "afterJudge", dir, key)
	awaitSignal(t, expiry.signals, "stopped")
	startHelper(t, "put", "", dir, key).finish(t)
	sendSignal(t, expiry.signals, "go")
	if out := expiry.finish(t); strings.Contains(out, "DELETE") {
		t.Errorf("the pass deleted an object it did not judge:\n%s", out)
	}
	wantNewObject(t, l, key)
}

// TestLifecycle_TwoProcesses_ExpiryDuringUpload: a slow upload does not keep
// the pass of another process waiting.
func TestLifecycle_TwoProcesses_ExpiryDuringUpload(t *testing.T) {
	dir, key := t.TempDir(), "logs/a"
	l := openStores(t, dir, 1)[0]
	putOldObject(t, l, key)
	putOldObject(t, l, "logs/b")

	writer := startHelper(t, "put", "body", dir, key)
	awaitSignal(t, writer.signals, "stopped")
	start := time.Now()
	startHelper(t, "expire", "", dir, key).finish(t)
	if took := time.Since(start); took > storeLockWait/2 {
		t.Errorf("the pass took %v beside an upload", took)
	}
	requireNoKeys(t, l)

	sendSignal(t, writer.signals, "go")
	writer.finish(t)
	wantNewObject(t, l, key)
}

// TestStoreLock_ReleasedWhenHolderIsKilled: the lock does not outlive the
// process that held it.
func TestStoreLock_ReleasedWhenHolderIsKilled(t *testing.T) {
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	putOldObject(t, l, "logs/a")

	holder := startHelper(t, "hold", "", dir, "")
	awaitSignal(t, holder.signals, "stopped")
	requireStoreLock(t, l, true, false)
	if err := holder.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-holder.done

	if err := l.Put("other", strings.NewReader("new")); err != nil {
		t.Errorf("Put after the holder was killed = %v", err)
	}
	if err := l.AddPolicy(expirePolicy); err != nil {
		t.Fatal(err)
	}
	l.processLifecycle(t.Context())
	if _, err := os.Stat(filepath.Join(dir, common.StoreLockName)); err != nil {
		t.Errorf("lock file: %v", err)
	}
	keys, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "other" {
		t.Errorf("List() = %v, want only \"other\"", keys)
	}
}

// publisher is a call that publishes an object, or its metadata, with content
// type newContentType.
type publisher struct {
	name string
	// key is stored before the call when stored is set.
	stored bool
	// prepare returns the call.
	prepare func(t *testing.T, l *Local, key string) func(context.Context) error
}

var publishers = []publisher{
	{name: "PutWithMetadata", prepare: func(_ *testing.T, l *Local, key string) func(context.Context) error {
		return func(ctx context.Context) error {
			return l.PutWithMetadata(ctx, key, strings.NewReader("new"), &common.Metadata{ContentType: newContentType})
		}
	}},
	{name: "UpdateMetadata", stored: true, prepare: func(_ *testing.T, l *Local, key string) func(context.Context) error {
		return func(ctx context.Context) error {
			return l.UpdateMetadata(ctx, key, &common.Metadata{ContentType: newContentType})
		}
	}},
	{name: "CompleteMultipartUpload", prepare: func(t *testing.T, l *Local, key string) func(context.Context) error {
		id, err := l.InitiateMultipartUpload(t.Context(), key, &common.Metadata{ContentType: newContentType})
		if err != nil {
			t.Fatal(err)
		}
		part, err := l.UploadPart(t.Context(), key, id, 1, strings.NewReader("new"), 3)
		if err != nil {
			t.Fatal(err)
		}
		return func(ctx context.Context) error {
			return l.CompleteMultipartUpload(ctx, key, id, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}})
		}
	}},
}

// preparePublisher returns p's call on key "logs/a" of l.
func preparePublisher(t *testing.T, p publisher, l *Local) (key string, call func(context.Context) error) {
	t.Helper()
	key = "logs/a"
	if p.stored {
		if err := l.Put(key, strings.NewReader("new")); err != nil {
			t.Fatal(err)
		}
	}
	return key, p.prepare(t, l, key)
}

// requireUnpublished checks that nothing p's call writes is visible.
func requireUnpublished(t *testing.T, p publisher, l *Local, key string) {
	t.Helper()
	if exists, err := l.Exists(context.Background(), key); err != nil || exists != p.stored {
		t.Errorf("Exists(%s) = %v, %v before the publish, want %v", key, exists, err, p.stored)
	}
	md, err := l.GetMetadata(context.Background(), key)
	if err == nil && md.ContentType == newContentType {
		t.Error("the new metadata is visible before the publish")
	}
}

// TestStoreLock_NotHeldWhileStaging: neither a slow reader nor the staging
// keeps the exclusive lock from anyone.
func TestStoreLock_NotHeldWhileStaging(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	body := &pausingReader{parts: []string{"n", "ew"}, pause: func() { requireStoreLock(t, stores[1], true, true) }}
	if err := stores[0].Put("logs/slow", body); err != nil {
		t.Fatal(err)
	}

	for _, p := range publishers {
		t.Run(p.name, func(t *testing.T) {
			stores := openStores(t, t.TempDir(), 2)
			a, b := stores[0], stores[1]
			key, call := preparePublisher(t, p, a)
			staged := false
			a.afterStage = func(string) {
				staged = true
				requireStoreLock(t, b, true, true)
				requireUnpublished(t, p, b, key)
			}
			if err := call(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !staged {
				t.Error("the call published nothing it had staged")
			}
			wantNewObject(t, b, key)
		})
	}
}

// TestStoreLock_PublishersWait: a call that publishes waits for the exclusive
// lock, and one that gives up leaves nothing behind.
func TestStoreLock_PublishersWait(t *testing.T) {
	// start runs p's call beside an exclusive lock and returns once the
	// call has staged its files.
	start := func(t *testing.T, p publisher, ctx context.Context) (l *Local, key string, release func(), done chan error) {
		t.Helper()
		stores := openStores(t, t.TempDir(), 2)
		key, call := preparePublisher(t, p, stores[0])
		staged := make(chan struct{})
		stores[0].afterStage = func(string) { close(staged) }
		release = mustLockStore(t, stores[1], true)
		done = make(chan error, 1)
		go func() { done <- call(ctx) }()
		<-staged
		return stores[1], key, release, done
	}

	for _, p := range publishers {
		t.Run(p.name+"/released", func(t *testing.T) {
			l, key, release, done := start(t, p, t.Context())
			select {
			case err := <-done:
				t.Fatalf("the call returned (%v) while the lock was held", err)
			case <-time.After(50 * time.Millisecond):
			}
			requireUnpublished(t, p, l, key)
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			wantNewObject(t, l, key)
		})
		t.Run(p.name+"/cancelled", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			l, key, release, done := start(t, p, ctx)
			defer release()
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("cancelled call = %v, want context.Canceled", err)
			}
			requireUnpublished(t, p, l, key)
			requireNoTempFiles(t, l.path)
		})
		t.Run(p.name+"/busy", func(t *testing.T) {
			setStoreLockWait(t, 50*time.Millisecond)
			l, key, release, done := start(t, p, t.Context())
			defer release()
			if err := <-done; !errors.Is(err, common.ErrUnavailable) {
				t.Errorf("call past the wait = %v, want ErrUnavailable", err)
			}
			requireUnpublished(t, p, l, key)
			requireNoTempFiles(t, l.path)
		})
	}
}

// TestUpdateMetadata_ObjectExpiredMeanwhile: an object another process removes
// while its new sidecar is staged does not leave a sidecar without an object.
func TestUpdateMetadata_ObjectExpiredMeanwhile(t *testing.T) {
	dir := t.TempDir()
	stores := openStores(t, dir, 2)
	a, b := stores[0], stores[1]
	if err := a.Put("logs/a", strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	if err := a.Put("logs/b", strings.NewReader("keeps the directory")); err != nil {
		t.Fatal(err)
	}
	a.afterStage = func(key string) {
		if err := b.Delete(key); err != nil {
			t.Error(err)
		}
	}
	if err := a.UpdateMetadata(t.Context(), "logs/a", &common.Metadata{ContentType: newContentType}); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("UpdateMetadata() = %v, want ErrKeyNotFound", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "logs/a"+metadataSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("sidecar of the removed object: %v, want none", err)
	}
	requireNoTempFiles(t, dir)
}

// errorRecorder counts the errors a pass logs and keeps the keys they name.
type errorRecorder struct {
	*adapters.NoOpLogger
	keys []any
}

func (r *errorRecorder) Error(_ context.Context, _ string, fields ...adapters.Field) {
	for _, f := range fields {
		if f.Key == "key" {
			r.keys = append(r.keys, f.Value)
		}
	}
}

// TestLifecycle_StoreLockBusyEndsPass: a pass waits for the lock once, not
// once per expired object, and the next pass starts over.
func TestLifecycle_StoreLockBusyEndsPass(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	putOldObject(t, a, "logs/a")
	putOldObject(t, a, "logs/b")
	if err := a.AddPolicy(expirePolicy); err != nil {
		t.Fatal(err)
	}
	logged := &errorRecorder{NoOpLogger: adapters.NewNoOpLogger().(*adapters.NoOpLogger)}
	a.SetLogger(logged)

	setStoreLockWait(t, 500*time.Millisecond)
	release := mustLockStore(t, b, false)
	start := time.Now()
	a.processLifecycle(t.Context())
	took := time.Since(start)
	release()
	if took < storeLockWait || took >= 2*storeLockWait {
		t.Errorf("the pass took %v, want one wait of %v", took, storeLockWait)
	}
	if len(logged.keys) != 1 || logged.keys[0] != "logs/a" {
		t.Errorf("logged keys = %v, want logs/a once", logged.keys)
	}
	wantContent(t, a, "logs/a", "old")
	wantContent(t, a, "logs/b", "old")

	a.processLifecycle(t.Context())
	requireNoKeys(t, a)
}

// TestStoreLock_PassFinishesBesideSteadyWriters: writers that never pause do
// not starve a pass.
func TestStoreLock_PassFinishesBesideSteadyWriters(t *testing.T) {
	const writers, expired = 8, 200
	dir := t.TempDir()
	stores := openStores(t, dir, writers+1)
	pass := stores[writers]
	if err := os.Mkdir(filepath.Join(dir, "logs"), 0750); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for i := range expired {
		path := filepath.Join(dir, "logs", fmt.Sprintf("%03d", i))
		if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := pass.AddPolicy(expirePolicy); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var puts atomic.Int64
	var wg sync.WaitGroup
	for i, l := range stores[:writers] {
		wg.Go(func() {
			for n := 0; !stop.Load(); n++ {
				if err := l.Put(fmt.Sprintf("new/%d-%d", i, n%10), strings.NewReader("new")); err != nil {
					t.Errorf("Put beside a pass = %v", err)
					return
				}
				puts.Add(1)
			}
		})
	}
	for puts.Load() < writers && !t.Failed() {
		time.Sleep(time.Millisecond)
	}
	pass.processLifecycle(t.Context())
	stop.Store(true)
	wg.Wait()

	left, err := pass.List("logs/")
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("%d of %d expired objects are left after one pass", len(left), expired)
	}
}

// TestDeleteIfUnmodified_SecondStorePutSurvives: a put through another store
// between the listing and the call is not deleted, and a held lock is waited
// for.
func TestDeleteIfUnmodified_SecondStorePutSurvives(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	putOldObject(t, a, "logs/a")
	listed, err := a.ObservedMetadata(t.Context(), "logs/a")
	if err != nil {
		t.Fatal(err)
	}

	setStoreLockWait(t, 20*time.Millisecond)
	release := mustLockStore(t, b, false)
	if err := a.DeleteIfUnmodified(t.Context(), "logs/a", listed.LastModified); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("DeleteIfUnmodified beside a publisher = %v, want ErrUnavailable", err)
	}
	release()

	if err := b.PutWithMetadata(t.Context(), "logs/a", strings.NewReader("new"), &common.Metadata{ContentType: newContentType}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteIfUnmodified(t.Context(), "logs/a", listed.LastModified); !errors.Is(err, common.ErrObjectChanged) {
		t.Errorf("DeleteIfUnmodified(old revision) = %v, want ErrObjectChanged", err)
	}
	wantNewObject(t, a, "logs/a")
}
