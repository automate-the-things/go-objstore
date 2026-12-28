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
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// lifecyclePasses are the two ways a pass runs. The manual one fails the test
// on any error.
var lifecyclePasses = map[string]func(t *testing.T, l *Local){
	"scheduled pass": func(t *testing.T, l *Local) { l.processLifecycle(t.Context()) },
	"manual pass":    func(t *testing.T, l *Local) { manualPass(t, l) },
	"manual pass over the encrypted store": func(t *testing.T, l *Local) {
		manualPass(t, common.NewEncryptedStorage(l, rotatedFactory("first")))
	},
}

// manualPass runs the pass that the servers and the CLI run on storage.
func manualPass(t *testing.T, storage common.Storage) {
	t.Helper()
	rules, err := lifecycle.ReadRules(storage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.Apply(t.Context(), storage, rules, lifecycle.Options{
		Backend:  "local",
		PageSize: 100,
		OnError:  func(key, action string, err error) { t.Errorf("%s of %s: %v", action, key, err) },
	}); err != nil {
		t.Errorf("Apply = %v", err)
	}
}

// beforeExclusiveLock runs change once, when a call is about to wait for the
// exclusive store lock.
func beforeExclusiveLock(t *testing.T, change func()) (ran func() bool) {
	t.Helper()
	old, done := lockStoreFile, false
	lockStoreFile = func(l *Local, ctx context.Context, exclusive bool) (func(), error) {
		if exclusive && !done {
			done = true
			change()
		}
		return old(l, ctx, exclusive)
	}
	t.Cleanup(func() { lockStoreFile = old })
	return func() bool { return done }
}

func expireLogs() common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: "expire-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
}

// TestLifecycle_PolicyChangedWhileWaitingForStoreLock: a pass has read the
// policy and waits for the store lock when another process removes the policy
// or extends its retention. The object stays.
func TestLifecycle_PolicyChangedWhileWaitingForStoreLock(t *testing.T) {
	const key = "logs/a"
	longer := expireLogs()
	longer.Retention = 30 * 24 * time.Hour
	for name, change := range map[string]func(other *Local) error{
		"removed":          func(other *Local) error { return other.RemovePolicy("expire-logs") },
		"longer retention": func(other *Local) error { return other.AddPolicy(longer) },
	} {
		for path, pass := range lifecyclePasses {
			t.Run(name+", "+path, func(t *testing.T) {
				dir := t.TempDir()
				l, other := persistentStore(t, dir), persistentStore(t, dir)
				putOldObject(t, l, key)
				mustAddPolicy(t, l, expireLogs())
				waited := beforeExclusiveLock(t, func() {
					if err := change(other); err != nil {
						t.Error(err)
					}
				})
				pass(t, l)
				if !waited() {
					t.Error("the pass did not ask for the store lock")
				}
				requireSource(t, l, key, true)
			})
		}
	}
}

// changedBeforeArchive runs change once, after a pass looked its policy up and
// before the store archives by it.
type changedBeforeArchive struct {
	*Local
	change func()
}

func (c *changedBeforeArchive) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination common.Archiver) error {
	c.change()
	return c.Local.ArchiveIfUnmodified(ctx, key, lastModified, destination)
}

// TestLifecycle_ManualArchiveKeepsItsPolicy: the policy a manual pass archives
// for is removed or replaced before the store begins the archive. The store
// sees the change although it never saw the old policy, and the object stays.
func TestLifecycle_ManualArchiveKeepsItsPolicy(t *testing.T) {
	const key = "logs/a"
	longer := archivePolicy(nil)
	longer.Retention = 30 * 24 * time.Hour
	for name, tc := range map[string]struct {
		change func(l, other *Local) error
		stays  bool
	}{
		"no change":         {func(_, _ *Local) error { return nil }, false},
		"removed":           {func(_, other *Local) error { return other.RemovePolicy("archive-logs") }, true},
		"longer retention":  {func(_, other *Local) error { return other.AddPolicy(longer) }, true},
		"other destination": {func(l, _ *Local) error { return l.AddPolicy(archivePolicy(&archiveStore{})) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l, other := persistentStore(t, dir), persistentStore(t, dir)
			putOldObject(t, l, key)
			mustAddPolicy(t, l, archivePolicy(&archiveStore{}))
			manualPass(t, &changedBeforeArchive{Local: l, change: func() {
				if err := tc.change(l, other); err != nil {
					t.Error(err)
				}
			}})
			requireSource(t, l, key, tc.stays)
		})
	}
}

// opaqueStore forwards what a pass needs and hides that the store can look a
// policy up again. It runs change after each listing.
type opaqueStore struct {
	common.Storage
	local  *Local
	change func()
}

func (o *opaqueStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := o.Storage.ListWithOptions(ctx, opts)
	o.change()
	return page, err
}

func (o *opaqueStore) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	return o.local.DeleteIfUnmodified(ctx, key, lastModified)
}

func (o *opaqueStore) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination common.Archiver) error {
	return o.local.ArchiveIfUnmodified(ctx, key, lastModified, destination)
}

// opaquePass runs a manual pass over an opaqueStore of l.
func opaquePass(t *testing.T, l *Local, change func()) error {
	t.Helper()
	store := &opaqueStore{Storage: l, local: l, change: change}
	rules, err := lifecycle.ReadRules(store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = lifecycle.Apply(t.Context(), store, rules, lifecycle.Options{
		Backend:  "local",
		PageSize: 100,
		OnError:  func(key, action string, err error) { t.Errorf("%s of %s: %v", action, key, err) },
	})
	return err
}

// TestLifecycle_OpaqueWrapperKeepsWithdrawnPolicy: the policy goes or changes
// after the listing of a pass over a wrapper that can look no policy up. The
// store finds that out itself, and the object stays.
func TestLifecycle_OpaqueWrapperKeepsWithdrawnPolicy(t *testing.T) {
	const key = "logs/a"
	longer := expireLogs()
	longer.Retention = 30 * 24 * time.Hour
	for name, tc := range map[string]struct {
		change func(l *Local) error
		stays  bool
	}{
		"no change":        {func(*Local) error { return nil }, false},
		"removed":          {func(l *Local) error { return l.RemovePolicy("expire-logs") }, true},
		"longer retention": {func(l *Local) error { return l.AddPolicy(longer) }, true},
	} {
		for kind, manager := range map[string]func() common.LifecycleManager{
			"policy file":      nil,
			"in memory":        func() common.LifecycleManager { return NewLifecycleManager() },
			"without revision": func() common.LifecycleManager { return readOnlyPolicies{NewLifecycleManager()} },
		} {
			t.Run(name+", "+kind, func(t *testing.T) {
				l := persistentStore(t, t.TempDir())
				if manager != nil {
					l.lifecycleManager = manager()
				}
				putOldObject(t, l, key)
				mustAddPolicy(t, l, expireLogs())
				if err := opaquePass(t, l, func() {
					if err := tc.change(l); err != nil {
						t.Error(err)
					}
				}); err != nil {
					t.Errorf("Apply = %v", err)
				}
				requireSource(t, l, key, tc.stays)
			})
		}
	}
}

// TestLifecycle_OpaqueWrapperArchives: a pass over a wrapper that can look no
// policy up archives by the policy the store finds itself. When the store has
// none with the same destination before the copy, it copies nothing. When the
// policy goes during the copy, the object stays. The pass names the policy in
// its error each time the object stays.
func TestLifecycle_OpaqueWrapperArchives(t *testing.T) {
	const key = "logs/a"
	remove := func(l *Local) error { return l.RemovePolicy("archive-logs") }
	none := func(*Local) error { return nil }
	plain := func(store *archiveStore) common.Archiver { return store }
	for name, tc := range map[string]struct {
		destination func(store *archiveStore) common.Archiver
		listed      func(l *Local) error // after the listing
		copied      func(l *Local) error // when the copy is read back
		copies      int
		stays       bool
	}{
		"no change":           {destination: plain, listed: none, copied: none, copies: 1},
		"removed":             {destination: plain, listed: remove, copied: none, stays: true},
		"removed during copy": {destination: plain, listed: none, copied: remove, copies: 1, stays: true},
		"other destination": {destination: plain, listed: func(l *Local) error {
			return l.AddPolicy(archivePolicy(&archiveStore{}))
		}, copied: none, stays: true},
		"destination without a comparison": {destination: func(store *archiveStore) common.Archiver {
			return taggedArchive{store, []string{"first"}}
		}, listed: none, copied: none, stays: true},
	} {
		for kind, manager := range map[string]func() common.LifecycleManager{
			"policy file":      nil,
			"in memory":        func() common.LifecycleManager { return NewLifecycleManager() },
			"without revision": func() common.LifecycleManager { return readOnlyPolicies{NewLifecycleManager()} },
		} {
			t.Run(name+", "+kind, func(t *testing.T) {
				l := persistentStore(t, t.TempDir())
				if manager != nil {
					l.lifecycleManager = manager()
				}
				putOldObject(t, l, key)
				store := &archiveStore{}
				store.onGet = func(_, stored string) (io.Reader, error) {
					return strings.NewReader(stored), tc.copied(l)
				}
				mustAddPolicy(t, l, archivePolicy(tc.destination(store)))
				err := opaquePass(t, l, func() {
					if err := tc.listed(l); err != nil {
						t.Error(err)
					}
				})
				switch {
				case !tc.stays && err != nil:
					t.Errorf("Apply = %v", err)
				case tc.stays && (!errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), "archive-logs")):
					t.Errorf("Apply = %v, want ErrNotSupported with the policy", err)
				}
				if len(store.puts) != tc.copies {
					t.Errorf("copied %q, want %d copies", store.puts, tc.copies)
				}
				requireSource(t, l, key, tc.stays)
			})
		}
	}
}

// TestLocal_DeleteForPolicyWithoutManager: a store without a lifecycle manager
// holds no policy, so a pass deletes nothing in it. A call of an application
// still does.
func TestLocal_DeleteForPolicyWithoutManager(t *testing.T) {
	const key = "logs/a"
	l := persistentStore(t, t.TempDir())
	putOldObject(t, l, key)
	mustAddPolicy(t, l, expireLogs())
	if err := opaquePass(t, l, func() { l.lifecycleManager = nil }); err != nil {
		t.Errorf("Apply = %v", err)
	}
	requireSource(t, l, key, true)
	if err := l.DeleteIfUnmodified(t.Context(), key, ageOf(t, l, key)); err != nil {
		t.Errorf("DeleteIfUnmodified() = %v", err)
	}
	requireSource(t, l, key, false)
}

// taggedArchive is a destination Go cannot compare.
type taggedArchive struct {
	*archiveStore
	tags []string
}

// readOnlyPolicies is a manager with nothing but the methods of the interface.
type readOnlyPolicies struct{ common.LifecycleManager }

// TestLifecycle_OtherDestinationOfSameType: the policy gets another destination
// during the copy, of a type whose values cannot be compared. The object stays,
// since the copy is not where the policy wants it. A manager that has no
// revisions cannot tell one such destination from another, so with it the
// object stays without a change too, and a pass that names its policy to the
// store makes no copy.
func TestLifecycle_OtherDestinationOfSameType(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		manager        func() common.LifecycleManager // nil for the one of the store
		changes, stays bool
		refused        bool // before the copy, by a pass that names its policy
	}{
		"policy file, changed":        {changes: true, stays: true},
		"policy file, unchanged":      {},
		"in memory, changed":          {manager: func() common.LifecycleManager { return NewLifecycleManager() }, changes: true, stays: true},
		"in memory, unchanged":        {manager: func() common.LifecycleManager { return NewLifecycleManager() }},
		"without revision, changed":   {manager: func() common.LifecycleManager { return readOnlyPolicies{NewLifecycleManager()} }, changes: true, stays: true, refused: true},
		"without revision, unchanged": {manager: func() common.LifecycleManager { return readOnlyPolicies{NewLifecycleManager()} }, stays: true, refused: true},
	} {
		for path, pass := range lifecyclePasses {
			t.Run(name+", "+path, func(t *testing.T) {
				l := persistentStore(t, t.TempDir())
				if tc.manager != nil {
					l.lifecycleManager = tc.manager()
				}
				putOldObject(t, l, key)
				first := &archiveStore{}
				first.onGet = func(_, stored string) (io.Reader, error) {
					if tc.changes {
						mustAddPolicy(t, l, archivePolicy(taggedArchive{&archiveStore{}, []string{"second"}}))
					}
					return strings.NewReader(stored), nil
				}
				mustAddPolicy(t, l, archivePolicy(taggedArchive{first, []string{"first"}}))
				pass(t, l)
				copies := 1
				if tc.refused && path != "scheduled pass" {
					copies = 0
				}
				if len(first.ended) != copies {
					t.Errorf("read back %v, want %d copies", first.ended, copies)
				}
				requireSource(t, l, key, tc.stays)
			})
		}
	}
}

// changeLogFunc is a ChangeLog that calls a function.
type changeLogFunc func(event ChangeEvent)

func (f changeLogFunc) RecordChange(event ChangeEvent) error { f(event); return nil }

// TestLifecycle_PolicyChangeWaitsForDelete: a policy change that comes while a
// pass deletes by the policy is not answered before the delete is done, in this
// process or another. So no object goes after the change was accepted.
func TestLifecycle_PolicyChangeWaitsForDelete(t *testing.T) {
	const key = "logs/a"
	for name, byOther := range map[string]bool{"this store": false, "another store": true} {
		for path, pass := range lifecyclePasses {
			t.Run(name+", "+path, func(t *testing.T) {
				dir := t.TempDir()
				l, changer := persistentStore(t, dir), persistentStore(t, dir)
				if !byOther {
					changer = l
				}
				putOldObject(t, l, key)
				mustAddPolicy(t, l, expireLogs())
				removed := make(chan error, 1)
				l.SetChangeLog(changeLogFunc(func(ChangeEvent) {
					// The delete is under way.
					go func() { removed <- changer.RemovePolicy("expire-logs") }()
					select {
					case err := <-removed:
						t.Errorf("RemovePolicy = %v during the delete, want it to wait", err)
						removed <- err
					case <-time.After(300 * time.Millisecond):
					}
				}))
				pass(t, l)
				requireSource(t, l, key, false)
				select {
				case err := <-removed:
					if err != nil {
						t.Errorf("RemovePolicy = %v", err)
					}
				case <-time.After(signalTimeout):
					t.Error("RemovePolicy did not return after the pass")
				}
			})
		}
	}
}
