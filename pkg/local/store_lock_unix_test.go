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
	"regexp"
	"slices"
	"strconv"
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

// mustLockStoreTurn takes the turn file through l, as a caller that waits for
// the store lock exclusively does.
func mustLockStoreTurn(t *testing.T, l *Local) (release func()) {
	t.Helper()
	release, err := l.lockRootFile(t.Context(), storeTurnName, true, errStoreLockBusy)
	if err != nil {
		t.Fatalf("lockRootFile(%s) = %v", storeTurnName, err)
	}
	return release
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
		{storeTurnName, mustLockStoreTurn},
		{archiveLockName, mustLockArchive},
		{publishLockOf("logs/a"), func(t *testing.T, l *Local) func() {
			t.Helper()
			release, err := l.lockToPublish(t.Context(), "logs/a")
			if err != nil {
				t.Fatal(err)
			}
			return release
		}},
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

			requireReserved(t, l, tc.name)
			requireNoKeys(t, l)
		})
	}
}

// requireReserved checks that no call on an object takes key.
func requireReserved(t *testing.T, l *Local, key string) {
	t.Helper()
	ctx := t.Context()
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
}

// TestStoreHold_NameIsReserved: the file a server holds its store with is no
// object, for a call on its name as for a listing.
func TestStoreHold_NameIsReserved(t *testing.T) {
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	mustHoldStore(t, l)
	info, err := os.Stat(filepath.Join(dir, storeHoldName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 || info.Size() != 0 {
		t.Errorf("hold file: mode %v, %d bytes, want 0600 and no bytes", info.Mode().Perm(), info.Size())
	}
	requireReserved(t, l, storeHoldName)
	requireNoKeys(t, l)
}

// mustHoldStore takes the hold of l's store until t ends.
func mustHoldStore(t *testing.T, l *Local) {
	t.Helper()
	root, err := l.fsRoot()
	if err != nil {
		t.Fatal(err)
	}
	release, err := l.holdStore(root)
	if err != nil || release == nil {
		t.Fatalf("holdStore() = %v, released by a func: %v", err, release != nil)
	}
	t.Cleanup(release)
}

// TestStoreHold_ChangeBesideHold: the hold refuses a policy change of a store
// without it after storeHoldWait, and is refused itself while a change is made.
func TestStoreHold_ChangeBesideHold(t *testing.T) {
	setStoreLockWait(t, 30*time.Millisecond)
	setStoreHoldWait(t, 30*time.Millisecond)
	dir := t.TempDir()
	stores := openStores(t, dir, 2)
	root, err := stores[0].fsRoot()
	if err != nil {
		t.Fatal(err)
	}

	done, err := stores[1].lockPolicyChange()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stores[0].holdStore(root); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("holdStore() during a change = %v, want ErrUnavailable", err)
	}
	done()

	release, err := stores[0].holdStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stores[1].lockPolicyChange(); !errors.Is(err, common.ErrUnavailable) || !strings.Contains(err.Error(), strconv.Quote(dir)) {
		t.Errorf("lockPolicyChange() of a held store = %v, want ErrUnavailable with the path", err)
	}
	release()
	done, err = stores[1].lockPolicyChange()
	if err != nil {
		t.Fatalf("lockPolicyChange() after the hold = %v", err)
	}
	done()
}

// setStoreHoldWait changes storeHoldWait until t ends.
func setStoreHoldWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := storeHoldWait
	storeHoldWait = d
	t.Cleanup(func() { storeHoldWait = old })
}

// openHolder opens a store on dir that keeps its policies in the file and holds
// the store, as a server does.
func openHolder(t *testing.T, dir string) *Local {
	t.Helper()
	l := new(Local)
	if err := l.Configure(holderSettings(dir), noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

func holderSettings(dir string) map[string]string {
	return map[string]string{"path": dir, "lifecycleManagerType": "persistent", "holdStore": "true"}
}

// requireRefused checks that a server's hold on dir refuses both policy changes
// of l, with an answer that names the store, and that the policy file stays.
func requireRefused(t *testing.T, l *Local, dir, id string) {
	t.Helper()
	file := filepath.Join(dir, common.LifecyclePolicyFile)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"AddPolicy":    l.AddPolicy(holdPolicy("refused")),
		"RemovePolicy": l.RemovePolicy(id),
	} {
		if !errors.Is(err, common.ErrUnavailable) || !strings.Contains(err.Error(), strconv.Quote(dir)) {
			t.Errorf("%s of a held store = %v, want ErrUnavailable with the path", name, err)
		}
	}
	after, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("the policy file changed from %s to %s", before, after)
	}
}

func holdPolicy(id string) common.LifecyclePolicy {
	policy := expirePolicy
	policy.ID = id
	return policy
}

// requirePolicies checks the IDs of the policies l has.
func requirePolicies(t *testing.T, l *Local, want ...string) {
	t.Helper()
	policies, err := l.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(policies))
	for i, policy := range policies {
		got[i] = policy.ID
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("policies = %q, want %q", got, want)
	}
}

// TestStoreHold_TwoProcesses_PolicyChangeRefused: while another process holds
// the store, a store without the setting changes no policy. It lists them and
// deletes objects all the same. Once the holder has closed its store the change
// is made.
func TestStoreHold_TwoProcesses_PolicyChangeRefused(t *testing.T) {
	setStoreHoldWait(t, 30*time.Millisecond)
	dir := t.TempDir()
	l := persistentStore(t, dir)
	mustAddPolicy(t, l, holdPolicy("first"))
	putOldObject(t, l, "logs/a")

	server := startHelper(t, roleServer, "", dir, "")
	awaitSignal(t, server.signals, "stopped")
	requireRefused(t, l, dir, "first")
	requirePolicies(t, l, "first")
	if err := l.DeleteIfUnmodified(t.Context(), "logs/a", ageOf(t, l, "logs/a")); err != nil {
		t.Errorf("DeleteIfUnmodified in a held store = %v", err)
	}
	requireNoKeys(t, l)

	sendSignal(t, server.signals, "go")
	server.finish(t)
	mustAddPolicy(t, l, holdPolicy("second"))
	requirePolicies(t, l, "first", "second")
}

// TestStoreHold_ReleasedWhenHolderIsKilled: a killed server leaves the file
// without a lock, and the next change needs no cleaning.
func TestStoreHold_ReleasedWhenHolderIsKilled(t *testing.T) {
	setStoreHoldWait(t, 30*time.Millisecond)
	dir := t.TempDir()
	l := persistentStore(t, dir)
	mustAddPolicy(t, l, holdPolicy("first"))

	server := startHelper(t, roleServer, "", dir, "")
	awaitSignal(t, server.signals, "stopped")
	requireRefused(t, l, dir, "first")
	if err := server.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-server.done

	if _, err := os.Stat(filepath.Join(dir, storeHoldName)); err != nil {
		t.Errorf("hold file: %v", err)
	}
	mustAddPolicy(t, l, holdPolicy("second"))
	requirePolicies(t, l, "first", "second")
}

// TestStoreHold_HoldersChangePolicies: two servers hold one store, and each
// changes the policies of the other. A store without the setting is refused
// until both are closed, also after one of them was configured again.
func TestStoreHold_HoldersChangePolicies(t *testing.T) {
	setStoreHoldWait(t, 30*time.Millisecond)
	dir := t.TempDir()
	first, second, other := openHolder(t, dir), openHolder(t, dir), persistentStore(t, dir)
	mustAddPolicy(t, first, holdPolicy("of-first"))
	mustAddPolicy(t, second, holdPolicy("of-second"))
	mustAddPolicy(t, second, holdPolicy("kept"))
	if err := errors.Join(first.RemovePolicy("of-second"), second.RemovePolicy("of-first")); err != nil {
		t.Fatal(err)
	}
	requirePolicies(t, first, "kept")

	requireRefused(t, other, dir, "kept")
	first.Close()
	requireRefused(t, other, dir, "kept")
	if err := second.Configure(holderSettings(dir), noCreds); err != nil {
		t.Fatal(err)
	}
	requireRefused(t, other, dir, "kept")
	second.Close()
	if err := other.RemovePolicy("kept"); err != nil {
		t.Errorf("RemovePolicy after both holders closed = %v", err)
	}
	requirePolicies(t, other)
}

// TestStoreHold_ReleasedByFailedConfigure: a store that does not open holds
// nothing, and a store configured again without the setting holds no longer.
func TestStoreHold_ReleasedByFailedConfigure(t *testing.T) {
	setStoreHoldWait(t, 30*time.Millisecond)
	dir := t.TempDir()
	policyFile := filepath.Join(dir, common.LifecyclePolicyFile)
	if err := os.WriteFile(policyFile, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	l := new(Local)
	t.Cleanup(l.Close)
	if err := l.Configure(holderSettings(dir), noCreds); err == nil {
		t.Fatal("a store with a broken policy file opened")
	}
	other := openStores(t, dir, 1)[0]
	mustAddPolicy(t, other, holdPolicy("a"))

	if err := os.Remove(policyFile); err != nil {
		t.Fatal(err)
	}
	if err := l.Configure(holderSettings(dir), noCreds); err != nil {
		t.Fatal(err)
	}
	if err := other.AddPolicy(holdPolicy("b")); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("AddPolicy of a held store = %v, want ErrUnavailable", err)
	}
	if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	mustAddPolicy(t, other, holdPolicy("b"))
}

// TestStoreHold_OpenWaitsForPolicyChange: a server opens its store when the
// policy change under way is made, and not at all when that takes too long.
func TestStoreHold_OpenWaitsForPolicyChange(t *testing.T) {
	dir := t.TempDir()
	changer := persistentStore(t, dir)
	done, err := changer.lockPolicyChange()
	if err != nil {
		t.Fatal(err)
	}
	server := new(Local)
	t.Cleanup(server.Close)
	opened := make(chan error, 1)
	go func() { opened <- server.Configure(holderSettings(dir), noCreds) }()
	select {
	case err := <-opened:
		t.Errorf("Configure() during a policy change = %v, want it to wait", err)
		done()
	case <-time.After(100 * time.Millisecond):
		done()
		if err := <-opened; err != nil {
			t.Errorf("Configure() after the policy change = %v", err)
		}
	}
	server.Close()

	setStoreLockWait(t, 30*time.Millisecond)
	done, err = changer.lockPolicyChange()
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if err := server.Configure(holderSettings(dir), noCreds); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("Configure() past storeLockWait = %v, want ErrUnavailable", err)
	}
}

// TestStoreHold_TwoChangesWithoutServer: stores that do not hold are not taken
// for a server by each other.
func TestStoreHold_TwoChangesWithoutServer(t *testing.T) {
	dir := t.TempDir()
	stores := []*Local{persistentStore(t, dir), persistentStore(t, dir)}
	var want []string
	var wg sync.WaitGroup
	for i, l := range stores {
		for n := range 5 {
			id := fmt.Sprintf("%d-%d", i, n)
			want = append(want, id)
			wg.Go(func() {
				if err := l.AddPolicy(holdPolicy(id)); err != nil {
					t.Errorf("AddPolicy(%s) = %v", id, err)
				}
			})
		}
	}
	wg.Wait()
	requirePolicies(t, persistentStore(t, dir), want...)
}

// TestStoreHold_ChangesOfOneStoreQueue: changes of one Local that wait longer
// than storeHoldWait for each other are not refused.
func TestStoreHold_ChangesOfOneStoreQueue(t *testing.T) {
	setStoreHoldWait(t, 30*time.Millisecond)
	l := persistentStore(t, t.TempDir())
	done, err := l.lockPolicyChange()
	if err != nil {
		t.Fatal(err)
	}
	added := make(chan error, 1)
	go func() { added <- l.AddPolicy(holdPolicy("second")) }()
	time.Sleep(4 * storeHoldWait)
	done()
	if err := <-added; err != nil {
		t.Errorf("AddPolicy after another change of the store = %v", err)
	}
}

// warnRecorder keeps the warnings it is given.
type warnRecorder struct {
	*adapters.NoOpLogger
	warnings []string
}

func (r *warnRecorder) Warn(_ context.Context, msg string, _ ...adapters.Field) {
	r.warnings = append(r.warnings, msg)
}

// TestStoreHold_NoLockPlatformChangesAsBefore: where the platform has no lock a
// server opens its store, says once that it does not hold it, and the changes of
// other stores are made.
func TestStoreHold_NoLockPlatformChangesAsBefore(t *testing.T) {
	withoutFileLock(t)
	old := lockHoldFile
	t.Cleanup(func() { lockHoldFile = old })
	lockHoldFile = func(context.Context, *os.Root, string, bool, time.Time, error) (func(), error) {
		return nil, fmt.Errorf("%w: no lock in this test", common.ErrNotSupported)
	}
	dir := t.TempDir()
	log := &warnRecorder{NoOpLogger: &adapters.NoOpLogger{}}
	server := new(Local)
	server.SetLogger(log)
	t.Cleanup(server.Close)
	if err := server.Configure(holderSettings(dir), noCreds); err != nil {
		t.Fatal(err)
	}
	if len(log.warnings) != 1 {
		t.Errorf("warnings = %q, want one", log.warnings)
	}
	mustAddPolicy(t, persistentStore(t, dir), holdPolicy("other"))
	mustAddPolicy(t, server, holdPolicy("own"))
	requirePolicies(t, server, "other", "own")
}

// TestStoreHold_ReadOnlyDirectory: in a directory this process cannot write, a
// server opens its store without the hold. A policy kept in memory is added there
// while no hold file exists, and refused when one exists that cannot be opened.
func TestStoreHold_ReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	log := &warnRecorder{NoOpLogger: &adapters.NoOpLogger{}}
	server := new(Local)
	server.SetLogger(log)
	t.Cleanup(server.Close)
	if err := server.Configure(map[string]string{"path": dir, "holdStore": "true"}, noCreds); err != nil {
		t.Fatal(err)
	}
	if len(log.warnings) != 1 {
		t.Errorf("warnings = %q, want one", log.warnings)
	}
	mustAddPolicy(t, server, holdPolicy("a"))

	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, storeHoldName), nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := server.AddPolicy(holdPolicy("b")); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("AddPolicy beside a hold file of another user = %v, want ErrPermission", err)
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
	putOldBody(t, l, key, oldBody)
}

// putOldBody stores body under key through l and makes the object 48 hours old.
func putOldBody(t *testing.T, l *Local, key, body string) {
	t.Helper()
	if err := l.Put(key, strings.NewReader(body)); err != nil {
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

// storeFiles returns the names of the files a store keeps in its root.
func storeFiles() []string {
	names := []string{storeHoldName, common.StoreLockName, storeTurnName, archiveLockName, archiveIDName}
	for n := range uint32(publishLocks) {
		names = append(names, publishLockName(n))
	}
	return names
}

// requireNoTempFiles checks that no write left a temporary file below dir.
func requireNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), tmpFilePrefix) &&
			!slices.Contains(storeFiles(), d.Name()) {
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

// Role server holds the store, as a server does, from its stop to "go".
const roleServer = "server"

// TestStoreLockHelperProcess is the second process of the tests below. It
// does nothing in a normal test run. At its stop it signals "stopped" and
// waits for "go".
func TestStoreLockHelperProcess(t *testing.T) {
	role := os.Getenv(helperRole)
	if role == "" {
		t.Skip("runs only as a child of the two-process tests")
	}
	signals, key := os.Getenv(helperSignals), os.Getenv(helperKey)
	if role == roleServer {
		l := openHolder(t, os.Getenv(helperStore))
		sendSignal(t, signals, "stopped")
		awaitSignal(t, signals, "go")
		l.Close()
		return
	}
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

// overlapHolds keeps the store lock shared without a gap: each holder releases
// only after the next one, in another of stores, has the lock. A next one that
// is kept waiting for a second does not keep the holder. It returns once the
// first has the lock; stop ends the holds and returns how many there were.
func overlapHolds(t *testing.T, stores []*Local) (stop func() (holds int)) {
	t.Helper()
	const patience = time.Second
	type grant struct {
		release func()
		err     error
	}
	held := mustLockStore(t, stores[0], false)
	done, ended := make(chan struct{}), make(chan struct{})
	n := 1
	go func() {
		defer close(ended)
		for {
			select {
			case <-done:
				held()
				return
			default:
			}
			granted := make(chan grant, 1)
			go func(l *Local) {
				release, err := l.lockStore(context.WithoutCancel(t.Context()), false)
				granted <- grant{release, err}
			}(stores[n%len(stores)])
			var next grant
			select {
			case next = <-granted:
				held()
			case <-time.After(patience):
				held()
				next = <-granted
			}
			if next.err != nil {
				t.Errorf("shared holder %d = %v", n, next.err)
				return
			}
			held = next.release
			n++
		}
	}()
	return func() int {
		close(done)
		<-ended
		return n
	}
}

// TestStoreLock_ExclusiveBesideOverlappingHolders: a caller that wants the lock
// exclusively gets it, time after time, though shared holders in two stores
// never leave it free by themselves.
func TestStoreLock_ExclusiveBesideOverlappingHolders(t *testing.T) {
	stores := openStores(t, t.TempDir(), 3)
	stop := overlapHolds(t, stores[:2])
	for i := range 3 {
		release, err := stores[2].lockStore(t.Context(), true)
		if err != nil {
			t.Errorf("exclusive lock %d beside shared holders = %v", i, err)
			break
		}
		release()
	}
	if holds := stop(); holds < 2 {
		t.Errorf("%d shared holds, want some after the first", holds)
	}
}

// TestStoreLock_SharedBesideRepeatedExclusive: callers in several stores that
// take the lock exclusively again and again, as passes do, leave a writer its
// turn each time.
func TestStoreLock_SharedBesideRepeatedExclusive(t *testing.T) {
	const passes, writes = 3, 25
	stores := openStores(t, t.TempDir(), passes+1)
	var stop atomic.Bool
	var wg sync.WaitGroup
	for _, l := range stores[:passes] {
		wg.Go(func() {
			for !stop.Load() {
				release, err := l.lockStore(t.Context(), true)
				if err != nil {
					t.Errorf("exclusive lock beside others = %v", err)
					return
				}
				time.Sleep(time.Millisecond)
				release()
			}
		})
	}
	for i := range writes {
		release, err := stores[passes].lockStore(t.Context(), false)
		if err != nil {
			t.Errorf("shared lock %d beside exclusive callers = %v", i, err)
			break
		}
		release()
	}
	stop.Store(true)
	wg.Wait()
}

// TestStoreLock_OneWaitForTurnAndLock: the wait for the turn and the wait for
// the lock after it are one wait together.
func TestStoreLock_OneWaitForTurnAndLock(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	setStoreLockWait(t, time.Second)
	holder := mustLockStore(t, stores[0], false)
	defer holder()
	turn := mustLockStoreTurn(t, stores[0])
	timer := time.AfterFunc(storeLockWait*3/5, turn)
	defer timer.Stop()

	start := time.Now()
	_, err := stores[1].lockStore(t.Context(), true)
	took := time.Since(start)
	if !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("lockStore beside a holder = %v, want ErrUnavailable", err)
	}
	if took < storeLockWait || took >= storeLockWait*3/2 {
		t.Errorf("lockStore waited %v, want one wait of %v", took, storeLockWait)
	}
}

// TestStoreLock_TurnReleasedWhenWaiterIsKilled: a process that dies while it
// waits for the exclusive lock does not keep the writers waiting.
func TestStoreLock_TurnReleasedWhenWaiterIsKilled(t *testing.T) {
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	holder := mustLockStore(t, l, false)
	defer holder()

	waiter := startHelper(t, "hold", "", dir, "")
	root, err := l.fsRoot()
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(signalTimeout); ; time.Sleep(storeLockRetry) {
		release, err := lockToRemove(root, storeTurnName)
		if errors.Is(err, common.ErrUnavailable) {
			break // the other process has the turn
		}
		if err != nil {
			t.Fatal(err)
		}
		release()
		if time.Now().After(deadline) {
			t.Fatal("the other process waits without the turn")
		}
	}
	requireStoreLock(t, l, false, false)
	if err := waiter.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-waiter.done
	requireStoreLock(t, l, false, true)
}

// TestDeleteIfUnmodified_SecondStorePutSurvives: a put through another store
// between the listing and the call is not deleted, and a held lock is waited
// for.
func TestDeleteIfUnmodified_SecondStorePutSurvives(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	putOldObject(t, a, "logs/a")
	listed := ageOf(t, a, "logs/a")

	setStoreLockWait(t, 20*time.Millisecond)
	release := mustLockStore(t, b, false)
	if err := a.DeleteIfUnmodified(t.Context(), "logs/a", listed); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("DeleteIfUnmodified beside a publisher = %v, want ErrUnavailable", err)
	}
	release()

	if err := b.PutWithMetadata(t.Context(), "logs/a", strings.NewReader("new"), &common.Metadata{ContentType: newContentType}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteIfUnmodified(t.Context(), "logs/a", listed); !errors.Is(err, common.ErrObjectChanged) {
		t.Errorf("DeleteIfUnmodified(old revision) = %v, want ErrObjectChanged", err)
	}
	wantNewObject(t, a, "logs/a")
}

var archiveIDPattern = regexp.MustCompile("^[A-Z2-7]{26}$")

// requireArchiveID returns the archive ID in the directory of l.
func requireArchiveID(t *testing.T, l *Local) string {
	t.Helper()
	path := filepath.Join(l.path, archiveIDName)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	id, ended := strings.CutSuffix(string(content), "\n")
	if !ended || !archiveIDPattern.MatchString(id) {
		t.Fatalf("archive ID file holds %q, want an ID of 26 characters and a line end", content)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode of the archive ID file = %v, want 0600", info.Mode().Perm())
	}
	return id
}

// requireKeys fails the test when l holds other objects than those of want.
func requireKeys(t *testing.T, l *Local, want ...string) {
	t.Helper()
	keys, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Errorf("List() = %v, want %v", keys, want)
	}
}

// TestArchivePrefix_TwoStoresOneDestinationKeepBothCopies: stores that archive
// one key to one destination keep both copies, each below its own store's
// archive ID.
func TestArchivePrefix_TwoStoresOneDestinationKeepBothCopies(t *testing.T) {
	const key = "logs/a"
	bodies := []string{"of the first store", "of the second store"}
	for name, tc := range map[string]struct {
		open    func(*testing.T) []*Local
		archive func(*testing.T, *Local, common.Archiver)
	}{
		"a pass of each of two directories": {
			open: func(t *testing.T) []*Local {
				t.Helper()
				return append(openStores(t, t.TempDir(), 1), openStores(t, t.TempDir(), 1)...)
			},
			archive: func(t *testing.T, l *Local, destination common.Archiver) {
				t.Helper()
				mustAddPolicy(t, l, archivePolicy(destination))
				l.processLifecycle(t.Context())
			},
		},
		"ArchiveIfUnmodified on two buckets": {
			open: func(t *testing.T) []*Local {
				t.Helper()
				b, err := NewBuckets(map[string]string{"bucketRoot": t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				stores := make([]*Local, 0, len(bodies))
				for _, bucket := range []string{"first", "second"} {
					if err := b.CreateBucket(t.Context(), bucket); err != nil {
						t.Fatal(err)
					}
					st, err := b.Bucket(t.Context(), bucket)
					if err != nil {
						t.Fatal(err)
					}
					l := st.(*Local)
					t.Cleanup(l.Close)
					stores = append(stores, l)
				}
				return stores
			},
			archive: func(t *testing.T, l *Local, destination common.Archiver) {
				t.Helper()
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			stores := tc.open(t)
			destination := openStores(t, t.TempDir(), 1)[0]
			for i, l := range stores {
				putOldBody(t, l, key, bodies[i])
			}
			for _, l := range stores {
				tc.archive(t, l, destination)
			}

			first, second := requireArchiveID(t, stores[0]), requireArchiveID(t, stores[1])
			if first == second {
				t.Errorf("both stores have the archive ID %s", first)
			}
			wantContent(t, destination, first+"/"+key, bodies[0])
			wantContent(t, destination, second+"/"+key, bodies[1])
			requireKeys(t, destination, first+"/"+key, second+"/"+key)
			for _, l := range stores {
				requireSource(t, l, key, false)
			}
		})
	}
}

// TestArchivePrefix_OneForTheDirectory: all stores on a directory, also one
// opened later, archive below one prefix. The file that holds it is no object,
// and a store that lost it archives below a new one.
func TestArchivePrefix_OneForTheDirectory(t *testing.T) {
	dir := t.TempDir()
	destination := openStores(t, t.TempDir(), 1)[0]
	// pass archives a new object key in a pass of l and returns the archive ID.
	pass := func(l *Local, key string) string {
		t.Helper()
		putOldBody(t, l, key, key)
		mustAddPolicy(t, l, archivePolicy(destination))
		l.processLifecycle(t.Context())
		requireSource(t, l, key, false)
		return requireArchiveID(t, l)
	}

	stores := openStores(t, dir, 2)
	id := pass(stores[0], "logs/a")
	if got := pass(stores[1], "logs/b"); got != id {
		t.Errorf("archive ID after the second store's pass = %s, want %s", got, id)
	}
	reopened := openStores(t, dir, 1)[0]
	if got := pass(reopened, "logs/c"); got != id {
		t.Errorf("archive ID after the pass of a store opened again = %s, want %s", got, id)
	}
	copies := []string{id + "/logs/a", id + "/logs/b", id + "/logs/c"}
	requireKeys(t, destination, copies...)

	requireNoKeys(t, reopened)
	for name, call := range map[string]func() error{
		"Put":    func() error { return reopened.Put(archiveIDName, strings.NewReader("x")) },
		"Get":    func() error { _, err := reopened.Get(archiveIDName); return err },
		"Delete": func() error { return reopened.Delete(archiveIDName) },
	} {
		if err := call(); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("%s(%q) = %v, want ErrInvalidArgument", name, archiveIDName, err)
		}
	}
	if got := requireArchiveID(t, reopened); got != id {
		t.Errorf("archive ID after the refused calls = %s, want %s", got, id)
	}

	if err := os.Remove(filepath.Join(dir, archiveIDName)); err != nil {
		t.Fatal(err)
	}
	renewed := pass(reopened, "logs/d")
	if renewed == id {
		t.Errorf("archive ID after the file was removed = %s, want a new one", renewed)
	}
	requireKeys(t, destination, append(copies, renewed+"/logs/d")...)
	wantContent(t, destination, id+"/logs/a", "logs/a")
}

// TestArchivePrefix_DamagedFileArchivesNothing: a store whose archive ID file
// holds other content archives nothing and leaves the file as it is. A pass
// logs that once and still deletes.
func TestArchivePrefix_DamagedFileArchivesNothing(t *testing.T) {
	id := strings.Repeat("A", archiveIDLength)
	for name, content := range map[string]string{
		"empty":        "",
		"other text":   "other content\n",
		"no line end":  id,
		"a second ID":  id + "\n" + id + "\n",
		"a path":       "../" + id[3:] + "\n",
		"a lower case": strings.ToLower(id) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			destination := openStores(t, t.TempDir(), 1)[0]
			path := filepath.Join(l.path, archiveIDName)
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			kept := []string{"logs/a", "logs/b", "data/a"}
			for _, key := range append(kept, "tmp/a") {
				putOldObject(t, l, key)
			}
			mustAddPolicy(t, l, archivePolicy(destination))
			mustAddPolicy(t, l, common.LifecyclePolicy{ID: "archive-data", Prefix: "data/", Retention: time.Hour, Action: "archive", Destination: destination})
			mustAddPolicy(t, l, common.LifecyclePolicy{ID: "expire-tmp", Prefix: "tmp/", Retention: time.Hour, Action: "delete"})

			logged := newPassRecorder()
			l.SetLogger(logged)
			l.processLifecycle(t.Context())
			if len(logged.errors) != 1 || len(logged.warnings) != 0 ||
				!strings.Contains(fmt.Sprint(logged.errors[0]["error"]), archiveIDName) {
				t.Errorf("the pass logged errors %v and warnings %v, want one error that names %s", logged.errors, logged.warnings, archiveIDName)
			}
			requireSource(t, l, "tmp/a", false)

			err := l.ArchiveIfUnmodified(t.Context(), kept[0], ageOf(t, l, kept[0]), destination)
			if !errors.Is(err, common.ErrUnavailable) {
				t.Errorf("ArchiveIfUnmodified() = %v, want ErrUnavailable", err)
			}
			for _, key := range kept {
				requireSource(t, l, key, true)
			}
			requireNoKeys(t, destination)
			if got, err := os.ReadFile(path); err != nil || string(got) != content {
				t.Errorf("archive ID file holds %q, %v, want %q as before", got, err, content)
			}
		})
	}
}

// TestArchivePrefix_EarlierCopyUnderOwnKeyStays: a copy an earlier release made
// under the object's own key is neither replaced nor removed.
func TestArchivePrefix_EarlierCopyUnderOwnKeyStays(t *testing.T) {
	const key = "logs/a"
	l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
	if err := destination.Put(key, strings.NewReader("earlier copy")); err != nil {
		t.Fatal(err)
	}
	putOldObject(t, l, key)
	mustAddPolicy(t, l, archivePolicy(destination))
	l.processLifecycle(t.Context())

	name := requireArchiveID(t, l) + "/" + key
	wantContent(t, destination, name, oldBody)
	wantContent(t, destination, key, "earlier copy")
	requireKeys(t, destination, name, key)
	requireSource(t, l, key, false)
}
