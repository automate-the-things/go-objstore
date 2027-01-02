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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	keepDay    = 24 * time.Hour
	keepPrefix = "backups/db/"
	keepMarker = "_COMPLETE"
)

// keepObjects are the objects of a set beside its marker, in key order.
var keepObjects = []string{"a.dat", "m/deep.dat", "z.dat"}

// openKeepStore opens a store on dir that keeps its policies in a file.
func openKeepStore(t *testing.T, dir string) *Local {
	t.Helper()
	l := new(Local)
	if err := l.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

// newKeepStore opens a store in a new directory with a five-day policy that
// keeps the n newest sets.
func newKeepStore(t *testing.T, n int) *Local {
	t.Helper()
	l := openKeepStore(t, t.TempDir())
	mustAddPolicy(t, l, common.LifecyclePolicy{
		ID: "keep", Prefix: keepPrefix, Retention: 5 * keepDay, Action: actionDelete, KeepNewest: n,
	})
	return l
}

// putOfAge stores an object that is age old.
func putOfAge(t *testing.T, l *Local, key string, age time.Duration) {
	t.Helper()
	if err := l.Put(key, strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	setAge(t, l, age, key)
}

func setAge(t *testing.T, l *Local, age time.Duration, keys ...string) {
	t.Helper()
	for _, key := range keys {
		ageObject(t, l, l.path, key, time.Now().Add(-age))
	}
}

// putStopped stores a set without a marker and returns its keys.
func putStopped(t *testing.T, l *Local, name string, age time.Duration) []string {
	t.Helper()
	var keys []string
	for _, object := range keepObjects {
		key := keepPrefix + name + "/" + object
		putOfAge(t, l, key, age)
		keys = append(keys, key)
	}
	return keys
}

// putComplete stores a set with a marker and returns its keys.
func putComplete(t *testing.T, l *Local, name string, age time.Duration) []string {
	t.Helper()
	marker := keepPrefix + name + "/" + keepMarker
	keys := append(putStopped(t, l, name, age), marker)
	putOfAge(t, l, marker, age)
	return keys
}

// requireSetGone checks that no file of a set is left, also no metadata file.
func requireSetGone(t *testing.T, l *Local, name string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(l.path, keepPrefix, name)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of the directory of set %s: %v, want it gone", name, err)
	}
}

func TestKeepNewest_OfflineLongerThanRetention(t *testing.T) {
	l := newKeepStore(t, 1)
	putComplete(t, l, "1", 9*keepDay)
	putComplete(t, l, "2", 8*keepDay)
	newest := putComplete(t, l, "3", 7*keepDay)

	l.processLifecycle(t.Context())
	requireKeys(t, l, newest...)
	requireSetGone(t, l, "1")
	requireSetGone(t, l, "2")

	l.Close()
	next := openKeepStore(t, l.path)
	next.processLifecycle(t.Context())
	requireKeys(t, next, newest...)
}

func TestKeepNewest_FewerThanN(t *testing.T) {
	l := newKeepStore(t, 3)
	want := slices.Concat(putComplete(t, l, "1", 9*keepDay), putComplete(t, l, "2", 8*keepDay), putStopped(t, l, "0", 20*keepDay))
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
}

func TestKeepNewest_ExactlyN(t *testing.T) {
	l := newKeepStore(t, 2)
	want := slices.Concat(putComplete(t, l, "1", 9*keepDay), putComplete(t, l, "2", 8*keepDay))
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
}

func TestKeepNewest_YoungSetsCount(t *testing.T) {
	l := newKeepStore(t, 1)
	want := slices.Concat(putComplete(t, l, "3", keepDay), putComplete(t, l, "2", 3*keepDay))
	putComplete(t, l, "1", 7*keepDay)
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
}

func TestKeepNewest_SetExpiresAsAWhole(t *testing.T) {
	l := newKeepStore(t, 1)
	newest := putComplete(t, l, "2", keepDay)
	old := putComplete(t, l, "1", 9*keepDay)
	setAge(t, l, 2*keepDay, old[0])

	l.processLifecycle(t.Context())
	requireKeys(t, l, slices.Concat(newest, old)...)

	setAge(t, l, 6*keepDay, old[0])
	l.processLifecycle(t.Context())
	requireKeys(t, l, newest...)
	requireSetGone(t, l, "1")
}

func TestKeepNewest_StoppedNewerSetDoesNotCount(t *testing.T) {
	t.Run("older than the retention", func(t *testing.T) {
		l := newKeepStore(t, 1)
		complete := putComplete(t, l, "1", 9*keepDay)
		putStopped(t, l, "2", 6*keepDay)
		l.processLifecycle(t.Context())
		requireKeys(t, l, complete...)
		requireSetGone(t, l, "2")
	})
	t.Run("young", func(t *testing.T) {
		l := newKeepStore(t, 1)
		want := slices.Concat(putComplete(t, l, "1", 9*keepDay), putStopped(t, l, "2", keepDay))
		l.processLifecycle(t.Context())
		requireKeys(t, l, want...)
	})
}

func TestKeepNewest_NoCompleteSetDeletesNothing(t *testing.T) {
	l := newKeepStore(t, 1)
	want := slices.Concat(putStopped(t, l, "1", 9*keepDay), putStopped(t, l, "2", 8*keepDay))
	logged := newPassRecorder()
	l.SetLogger(logged)
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
	if len(logged.warnings) != 1 || len(logged.errors) != 0 || logged.warnings[0]["policy_id"] != "keep" {
		t.Errorf("logged warnings %v and errors %v, want one warning for the policy", logged.warnings, logged.errors)
	}
}

func TestKeepNewest_StoppedMarkerUploadNotCounted(t *testing.T) {
	l := newKeepStore(t, 1)
	complete := putComplete(t, l, "1", 9*keepDay)
	newer := putStopped(t, l, "2", keepDay)
	marker := keepPrefix + "2/" + keepMarker
	id, err := l.InitiateMultipartUpload(t.Context(), marker, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.UploadPart(t.Context(), marker, id, 1, strings.NewReader("abc"), 3); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(marker, iotest.ErrReader(errors.New("connection lost"))); err == nil {
		t.Fatal("Put of a reader that fails succeeded")
	}

	l.processLifecycle(t.Context())
	requireKeys(t, l, slices.Concat(complete, newer)...)
	if _, err := os.Stat(filepath.Join(l.path, stagingDir, id, "upload.json")); err != nil {
		t.Errorf("the staged upload is gone: %v", err)
	}
}

func TestKeepNewest_KeyOutsideSets(t *testing.T) {
	l := newKeepStore(t, 1)
	putComplete(t, l, "1", 9*keepDay)
	newest := putComplete(t, l, "2", 8*keepDay)
	direct := keepPrefix + "single.tar"
	putOfAge(t, l, direct, 6*keepDay)

	l.processLifecycle(t.Context())
	requireKeys(t, l, append(slices.Clone(newest), direct)...)

	mustAddPolicy(t, l, common.LifecyclePolicy{ID: "age", Prefix: keepPrefix, Retention: 5 * keepDay, Action: actionDelete})
	l.processLifecycle(t.Context())
	requireKeys(t, l, newest...)
}

func TestKeepNewest_EqualTimes(t *testing.T) {
	l := newKeepStore(t, 1)
	want := slices.Concat(putComplete(t, l, "1", 8*keepDay), putComplete(t, l, "2", 8*keepDay))
	putComplete(t, l, "3", 9*keepDay)
	same := time.Now().Add(-8 * keepDay)
	for _, key := range want {
		ageObject(t, l, l.path, key, same)
	}
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
}

func TestKeepNewest_AgeOnlyPolicyLeavesSets(t *testing.T) {
	l := newKeepStore(t, 1)
	mustAddPolicy(t, l, common.LifecyclePolicy{ID: "age", Prefix: "backups/", Retention: time.Hour, Action: actionDelete})
	want := slices.Concat(putComplete(t, l, "3", 2*keepDay), putComplete(t, l, "2", 3*keepDay), putStopped(t, l, "4", keepDay))
	putOfAge(t, l, "backups/other/old", 2*keepDay)
	putOfAge(t, l, keepPrefix+"direct", 2*keepDay)
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
}

func TestKeepNewest_ArchivePolicyLeavesSets(t *testing.T) {
	l := newKeepStore(t, 1)
	destination := &archiveStore{}
	mustAddPolicy(t, l, common.LifecyclePolicy{
		ID: "archive", Prefix: "backups/", Retention: time.Hour, Action: actionArchive, Destination: destination,
	})
	want := slices.Concat(putComplete(t, l, "2", 2*keepDay), putComplete(t, l, "1", 3*keepDay))
	outside := "backups/other/old"
	putOfAge(t, l, outside, 2*keepDay)
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
	if copied := []string{passCopyName(t, l, outside)}; !slices.Equal(destination.puts, copied) {
		t.Errorf("archived %v, want %v", destination.puts, copied)
	}
}

func TestKeepNewest_SetWrittenAfterListing(t *testing.T) {
	l := newKeepStore(t, 1)
	putComplete(t, l, "1", 9*keepDay)
	kept := putComplete(t, l, "2", 8*keepDay)
	var written []string
	l.afterList = func() {
		l.afterList = nil
		written = putComplete(t, l, "3", 0)
	}
	l.processLifecycle(t.Context())
	requireKeys(t, l, slices.Concat(kept, written)...)
	if len(written) == 0 {
		t.Fatal("the pass did not call the hook")
	}

	l.processLifecycle(t.Context())
	requireKeys(t, l, written...)
}

func TestKeepNewest_SetCompletedAfterListing(t *testing.T) {
	l := newKeepStore(t, 1)
	older := putComplete(t, l, "1", 9*keepDay)
	young := putStopped(t, l, "2", keepDay)
	marker := keepPrefix + "2/" + keepMarker
	l.afterList = func() {
		l.afterList = nil
		putOfAge(t, l, marker, 0)
	}
	l.processLifecycle(t.Context())
	young = append(young, marker)
	requireKeys(t, l, slices.Concat(older, young)...)

	l.processLifecycle(t.Context())
	requireKeys(t, l, young...)
}

func TestKeepNewest_ObjectReplacedDuringRemoval(t *testing.T) {
	l := newKeepStore(t, 1)
	old := putComplete(t, l, "1", 9*keepDay)
	kept := putComplete(t, l, "2", 8*keepDay)
	replaced, after := old[1], old[2]
	l.afterList = func() {
		l.afterList = nil
		if err := l.Put(replaced, strings.NewReader("new")); err != nil {
			t.Error(err)
		}
	}
	left := append(slices.Clone(kept), replaced, after)
	l.processLifecycle(t.Context())
	requireKeys(t, l, left...)
	wantContent(t, l, replaced, "new")

	// The set has a young time now.
	l.processLifecycle(t.Context())
	requireKeys(t, l, left...)

	setAge(t, l, 6*keepDay, replaced)
	l.processLifecycle(t.Context())
	requireKeys(t, l, kept...)
}

func TestKeepNewest_PassStoppedInsideSet(t *testing.T) {
	l := newKeepStore(t, 1)
	old := putComplete(t, l, "1", 9*keepDay)
	kept := putComplete(t, l, "2", 8*keepDay)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var removed []string
	l.afterSetRemoval = func(key string) {
		removed = append(removed, key)
		cancel()
	}
	l.processLifecycle(ctx)
	if want := []string{keepPrefix + "1/" + keepMarker}; !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	requireKeys(t, l, slices.Concat(kept, old[:len(keepObjects)])...)

	l.Close()
	next := openKeepStore(t, l.path)
	next.processLifecycle(t.Context())
	requireKeys(t, next, kept...)
	requireSetGone(t, next, "1")
}

func TestKeepNewest_StoreLockBusyRemovesNothing(t *testing.T) {
	l := newKeepStore(t, 1)
	all := slices.Concat(putComplete(t, l, "0", 10*keepDay), putComplete(t, l, "1", 9*keepDay))
	kept := putComplete(t, l, "2", 8*keepDay)
	logged := newPassRecorder()
	l.SetLogger(logged)

	setStoreLockWait(t, 500*time.Millisecond)
	release := mustLockStore(t, openStores(t, l.path, 1)[0], false)
	start := time.Now()
	l.processLifecycle(t.Context())
	took := time.Since(start)
	release()
	if took < storeLockWait || took >= 2*storeLockWait {
		t.Errorf("the pass took %v, want one wait of %v", took, storeLockWait)
	}
	if len(logged.errors) != 1 {
		t.Errorf("logged errors %v, want one", logged.errors)
	}
	requireKeys(t, l, slices.Concat(all, kept)...)

	l.processLifecycle(t.Context())
	requireKeys(t, l, kept...)
}

func TestKeepNewest_NoStoreLockDeletesNothing(t *testing.T) {
	l := newKeepStore(t, 1)
	want := slices.Concat(putComplete(t, l, "0", 10*keepDay), putComplete(t, l, "1", 9*keepDay), putComplete(t, l, "2", 8*keepDay))
	logged := newPassRecorder()
	l.SetLogger(logged)
	withoutFileLock(t)
	l.processLifecycle(t.Context())
	if len(logged.errors)+len(logged.warnings) != 1 {
		t.Errorf("logged errors %v and warnings %v, want one line", logged.errors, logged.warnings)
	}
	if err := l.Put("other", strings.NewReader("new")); err != nil {
		t.Errorf("Put() = %v", err)
	}
	requireKeys(t, l, append(want, "other")...)
}

// walkCancelContext ends when the store's walk has visited a few more entries.
type walkCancelContext struct {
	context.Context
	cancel context.CancelFunc
	l      *Local
	until  int64
}

func (c *walkCancelContext) Done() <-chan struct{} {
	if c.l.walkVisits.Load() >= c.until {
		c.cancel()
	}
	return c.Context.Done()
}

func TestKeepNewest_CancelledListingDeletesNothing(t *testing.T) {
	l := newKeepStore(t, 1)
	old := putComplete(t, l, "1", 9*keepDay)
	kept := putComplete(t, l, "2", 8*keepDay)
	l.afterList = func() { t.Error("the pass went on after its listing was cancelled") }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l.processLifecycle(&walkCancelContext{Context: ctx, cancel: cancel, l: l, until: l.walkVisits.Load() + 12})
	if ctx.Err() == nil {
		t.Fatal("the walk ended before the context did")
	}
	requireKeys(t, l, slices.Concat(old, kept)...)

	l.afterList = nil
	l.processLifecycle(t.Context())
	requireKeys(t, l, kept...)
}

// actUnprivileged makes file permissions count for the test. Root reads any
// directory, so as root the files below dir get another owner, and the process
// runs as that user until restore is called, or the test ends.
func actUnprivileged(t *testing.T, dir string) (restore func()) {
	t.Helper()
	if os.Geteuid() != 0 {
		return func() {}
	}
	const nobody = 65534
	if err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, nobody, -1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Seteuid(nobody); err != nil {
		t.Fatalf("switching to an unprivileged user: %v", err)
	}
	restore = func() {
		if err := syscall.Seteuid(0); err != nil {
			t.Errorf("switching back to root: %v", err)
		}
	}
	t.Cleanup(restore)
	return restore
}

func TestKeepNewest_UnreadableDirDeletesNothing(t *testing.T) {
	l := newKeepStore(t, 1)
	old := putComplete(t, l, "1", 9*keepDay)
	kept := putComplete(t, l, "2", 8*keepDay)
	logged := newPassRecorder()
	l.SetLogger(logged)

	closed := filepath.Join(l.path, keepPrefix, "1", "m")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	restore := actUnprivileged(t, l.path)
	if _, err := os.ReadDir(closed); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("ReadDir(%s) = %v, want a permission error", closed, err)
	}

	l.processLifecycle(t.Context())
	restore()
	if err := os.Chmod(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	requireKeys(t, l, slices.Concat(old, kept)...)
	if len(logged.errors) != 1 || len(logged.warnings) != 0 {
		t.Errorf("logged errors %v and warnings %v, want one error", logged.errors, logged.warnings)
	}

	l.processLifecycle(t.Context())
	requireKeys(t, l, kept...)
}

// TestKeepNewest_UnknownTimeDeletesNothing: an object whose time cannot be read
// keeps every set of its policy, and is logged once also when a second policy
// covers it.
func TestKeepNewest_UnknownTimeDeletesNothing(t *testing.T) {
	l := newKeepStore(t, 1)
	mustAddPolicy(t, l, common.LifecyclePolicy{ID: "age", Retention: 5 * keepDay, Action: actionDelete})
	old := putComplete(t, l, "1", 9*keepDay)
	kept := putComplete(t, l, "2", 8*keepDay)
	direct := keepPrefix + "direct"
	putOfAge(t, l, direct, 9*keepDay)
	putOfAge(t, l, "elsewhere", 9*keepDay)
	sidecar := filepath.Join(l.path, direct) + metadataSuffix
	sound, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	logged := newPassRecorder()
	l.SetLogger(logged)

	l.processLifecycle(t.Context())
	requireKeys(t, l, slices.Concat(old, kept, []string{direct})...)
	if len(logged.warnings) != 1 || logged.warnings[0]["key"] != direct {
		t.Errorf("logged warnings %v, want one for %s", logged.warnings, direct)
	}

	if err := os.WriteFile(sidecar, sound, 0o600); err != nil {
		t.Fatal(err)
	}
	l.processLifecycle(t.Context())
	requireKeys(t, l, kept...)
}

// TestKeepNewest_PolicyChangedAfterListing: a policy removed, or added again
// with another count, after the listing removes nothing in that pass.
func TestKeepNewest_PolicyChangedAfterListing(t *testing.T) {
	for name, change := range map[string]func(l *Local) error{
		"removed": func(l *Local) error { return l.RemovePolicy("keep") },
		"larger count": func(l *Local) error {
			return l.AddPolicy(common.LifecyclePolicy{
				ID: "keep", Prefix: keepPrefix, Retention: 5 * keepDay, Action: actionDelete, KeepNewest: 2,
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newKeepStore(t, 1)
			want := slices.Concat(putComplete(t, l, "1", 9*keepDay), putComplete(t, l, "2", 8*keepDay))
			l.afterList = func() {
				if err := change(l); err != nil {
					t.Error(err)
				}
			}
			l.processLifecycle(t.Context())
			requireKeys(t, l, want...)
		})
	}
}
