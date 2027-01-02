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
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/internal/wrappedstore"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	actionDelete  = "delete"
	actionArchive = "archive"

	// fieldKey names an object key in log fields and validation errors.
	fieldKey = "key"
)

// LifecycleManager is an in-memory lifecycle manager for the local storage backend.
type LifecycleManager struct {
	policies map[string]common.LifecyclePolicy
	// revisions holds the number of the AddPolicy call that added a policy,
	// and adds counts those calls.
	revisions map[string]uint64
	adds      uint64
	mutex     sync.RWMutex
	interval  time.Duration

	// onProcessed, when set before Run starts, is called after each
	// scheduled Process pass completes. It lets tests observe a pass
	// instead of sleeping for one.
	onProcessed func()
}

// NewLifecycleManager creates a new in-memory lifecycle manager.
func NewLifecycleManager() *LifecycleManager {
	return &LifecycleManager{
		policies: make(map[string]common.LifecyclePolicy),
		interval: time.Hour,
	}
}

// AddPolicy adds a new lifecycle policy.
func (lm *LifecycleManager) AddPolicy(policy common.LifecyclePolicy) error {
	if err := policy.ValidateWritable(); err != nil {
		return err
	}
	lm.mutex.Lock()
	defer lm.mutex.Unlock()
	lm.policies[policy.ID] = policy
	if lm.revisions == nil {
		lm.revisions = make(map[string]uint64)
	}
	lm.adds++
	lm.revisions[policy.ID] = lm.adds
	return nil
}

// RemovePolicy removes a lifecycle policy.
func (lm *LifecycleManager) RemovePolicy(id string) error {
	lm.mutex.Lock()
	defer lm.mutex.Unlock()
	delete(lm.policies, id)
	delete(lm.revisions, id)
	return nil
}

// GetPolicies returns all the lifecycle policies.
func (lm *LifecycleManager) GetPolicies() ([]common.LifecyclePolicy, error) {
	lm.mutex.RLock()
	defer lm.mutex.RUnlock()
	policies := make([]common.LifecyclePolicy, 0, len(lm.policies))
	for _, policy := range lm.policies {
		policies = append(policies, policy)
	}
	return policies, nil
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[common.LifecyclePolicy] {
		// An unexported method is found on a type that embeds *Local too.
		if source, ok := v.(interface {
			revisionHolder() policyrev.Holder[common.LifecyclePolicy]
		}); ok {
			return source.revisionHolder()
		}
		return nil
	})
}

func (lm *LifecycleManager) revisionHolder() policyrev.Holder[common.LifecyclePolicy] {
	return memoryHolder{lm}
}

// revisionHolder is that of the store's lifecycle manager.
func (l *Local) revisionHolder() policyrev.Holder[common.LifecyclePolicy] {
	if l.lifecycleManager == nil {
		return nil
	}
	return holderOf(l.lifecycleManager)
}

// memoryHolder gives a pass the revisions of a LifecycleManager.
type memoryHolder struct{ lm *LifecycleManager }

// Held returns all the lifecycle policies with their revisions.
func (h memoryHolder) Held(ctx context.Context) ([]lifecycle.Held, error) {
	if err := policyrev.Poll(ctx, h.lm.mutex.TryRLock); err != nil {
		return nil, err
	}
	defer h.lm.mutex.RUnlock()
	return h.held(), nil
}

// held is Held. The caller holds the mutex.
func (h memoryHolder) held() []lifecycle.Held {
	policies := make([]lifecycle.Held, 0, len(h.lm.policies))
	for id, policy := range h.lm.policies {
		policies = append(policies, lifecycle.Held{Policy: policy, Revision: strconv.FormatUint(h.lm.revisions[id], 10)})
	}
	return policies
}

// WhileHeld implements policyrev.Holder. AddPolicy and RemovePolicy wait until
// act has returned.
func (h memoryHolder) WhileHeld(ctx context.Context, want []lifecycle.Held, act func()) (bool, error) {
	if err := policyrev.Poll(ctx, h.lm.mutex.TryRLock); err != nil {
		return false, err
	}
	defer h.lm.mutex.RUnlock()
	held := h.held()
	for i := range want {
		if _, ok := policyrev.Match(held, &want[i], lifecycle.SameRule); !ok {
			return false, nil
		}
	}
	act()
	return true, nil
}

// Run runs the lifecycle manager until ctx is cancelled.
// A pass is run once per interval tick; the goroutine exits cleanly when
// the context is done.
func (lm *LifecycleManager) Run(ctx context.Context, storage *Local) {
	ticker := time.NewTicker(lm.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			storage.applyLifecycle(ctx, lm)
			if lm.onProcessed != nil {
				lm.onProcessed()
			}
		}
	}
}

// Process runs a single pass applying lifecycle policies to the storage.
func (lm *LifecycleManager) Process(storage *Local) {
	storage.applyLifecycle(context.Background(), lm)
}

// lifecycleIntervalSetting names the setting that sets the time between
// scheduled lifecycle passes.
const lifecycleIntervalSetting = "lifecycleInterval"

// defaultLifecycleInterval is the time between scheduled lifecycle passes
// when lifecycleInterval is not set.
const defaultLifecycleInterval = time.Hour

// parseLifecycleInterval reads lifecycleInterval from settings. An absent
// or empty value gives the default; a value that does not parse as a Go
// duration, or is zero or negative, is refused.
func parseLifecycleInterval(settings map[string]string) (time.Duration, error) {
	raw := settings[lifecycleIntervalSetting]
	if raw == "" {
		return defaultLifecycleInterval, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%w: %s must be a positive duration, got %q", common.ErrInvalidArgument, lifecycleIntervalSetting, raw)
	}
	return d, nil
}

// runLifecycle runs a lifecycle pass every interval until ctx is done. Each
// pass reads the policies of the store's lifecycle manager, whatever its
// type, so persistent policies loaded at Configure fire on the schedule.
func (l *Local) runLifecycle(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.processLifecycle(ctx)
			if hook := l.lifecyclePassHook.Load(); hook != nil {
				(*hook)()
			}
		}
	}
}

// processLifecycle runs one lifecycle pass with the policies of the store's
// lifecycle manager.
func (l *Local) processLifecycle(ctx context.Context) {
	if l.lifecycleManager == nil {
		l.expireUploads()
		return
	}
	l.applyLifecycle(ctx, l.lifecycleManager)
}

// errPolicyChanged ends the walk for a policy the manager no longer holds.
var errPolicyChanged = lifecycle.ErrPolicyChanged

// policyReadError ends the whole pass: the policies could not be read again. A
// manual pass knows it as lifecycle.ErrPolicyUnread.
type policyReadError struct{ err error }

func (e *policyReadError) Error() string   { return e.err.Error() }
func (e *policyReadError) Unwrap() []error { return []error{e.err, lifecycle.ErrPolicyUnread} }

// storeLockError ends the walk: the store lock, or the archive lock, was not
// obtained, so the expired object key stays.
type storeLockError struct {
	key string
	err error
}

func (e *storeLockError) Error() string { return "store lock for " + e.key + ": " + e.err.Error() }
func (e *storeLockError) Unwrap() error { return e.err }

// logLifecycle reports what a pass could not do. A store no logger was set on
// reports to slog, as EnforceablePolicies does, and not to its no-op logger.
func (l *Local) logLifecycle(level slog.Level, msg string, err error, fields ...adapters.Field) {
	ctx := context.Background()
	fields = append(fields, adapters.Field{Key: "error", Value: err})
	if _, noop := l.logger.(*adapters.NoOpLogger); noop || l.logger == nil {
		attrs := make([]slog.Attr, len(fields))
		for i, f := range fields {
			attrs[i] = slog.Any(f.Key, f.Value)
		}
		slog.LogAttrs(ctx, level, msg, attrs...)
		return
	}
	if level >= slog.LevelError {
		l.logger.Error(ctx, msg, fields...)
		return
	}
	l.logger.Warn(ctx, msg, fields...)
}

// logUnknownAge reports an object the pass leaves alone because its metadata
// cannot be read.
func (l *Local) logUnknownAge(key string, err error) {
	l.logLifecycle(slog.LevelWarn, "lifecycle: object skipped, its age is unknown", err, adapters.Field{Key: fieldKey, Value: key})
}

// applyLifecycle drops uploads past their expiry and applies every policy
// the manager holds to the objects in the store. The pass ends when the
// policies cannot be read: without them no object is known to be expired. It
// ends as well when the store lock cannot be had: the pass waits for it once,
// not once per expired object, and the next pass starts over. Where the
// platform has no store lock, nothing is deleted or archived and that is
// logged once.
//
// When another archive keeps the archive lock for the whole wait, the pass logs
// that once and archives nothing more: the archive policies left are skipped,
// and the delete policies, which need no archive lock, still act. It is the
// same when the store's archive ID cannot be read or made.
//
// An archive policy without a destination, or with one that cannot be read
// back, or whose destination is in this store, is left out of the pass with one
// warning and its objects stay. Without a destination there is nowhere to copy
// them. Without the read back they could never be removed, so every pass would
// copy them again.
//
// A directory that cannot be read keeps its objects, and the pass goes on with
// the others. It logs each such directory once, and at its end all their errors.
//
// An object with a content type, a content encoding or custom metadata, such as
// the key ID of an encrypted one, is not copied to a destination that cannot
// keep it. The pass logs that once for a
// policy, at the first such object, and archives the policy's other objects.
func (l *Local) applyLifecycle(ctx context.Context, manager common.LifecycleManager) {
	// Uploads past their expiry are dropped on the same schedule as the
	// retention policies.
	l.expireUploads()

	// The walk reads the tree through the store's root, so a symlinked
	// directory below it is never followed.
	root, err := l.fsRoot()
	if err != nil {
		return
	}
	// The revisions of this one read authorize every removal of the pass.
	began, err := holderOf(manager).Held(ctx)
	if err != nil {
		l.logLifecycle(slog.LevelError, "lifecycle: reading policies failed", err)
		return
	}
	policies := make([]common.LifecyclePolicy, len(began))
	revisions := make(map[string]string, len(began))
	for i := range began {
		policies[i] = began[i].Policy
		revisions[began[i].Policy.ID] = began[i].Revision
	}

	// Each policy walks the tree, and a directory is reported once in a pass.
	var unreadErrs []error
	unreadDirs := make(map[string]bool)
	unreadDir := func(dir string, err error) {
		if unreadDirs[dir] {
			return
		}
		unreadDirs[dir] = true
		unreadErrs = append(unreadErrs, err)
		l.logLifecycle(slog.LevelError, "lifecycle: directory not read, its objects stay in the store", err,
			adapters.Field{Key: "directory", Value: filepath.ToSlash(dir)})
	}
	archivesStopped := false
	for _, policy := range common.EnforceablePolicies(ctx, policies) {
		if policy.Action == actionArchive {
			if archivesStopped {
				continue
			}
			err := errNoArchiveDestination
			if policy.Destination != nil {
				_, err = l.archiveReadBackOf(policy.Destination)
			}
			if err != nil {
				l.logNoReadBack(policy.ID, err)
				continue
			}
		}
		metadataWarned := false
		// walkReadable visits only objects (no sidecars, temp files, staged
		// uploads or reserved names), and an object's age is the
		// LastModified objectMetadata gives it, the same age ApplyPolicies
		// uses, so the schedule and a manual pass expire the same objects.
		walkFn := func(relPath string, d fs.DirEntry) error {
			key := filepath.ToSlash(relPath)
			if !strings.HasPrefix(key, policy.Prefix) {
				return nil
			}
			metadata, err := l.objectMetadata(relPath, d.Info)
			if err != nil {
				l.logUnknownAge(key, err)
				return nil
			}
			if metadata == nil {
				return nil
			}
			if time.Since(metadata.LastModified) <= policy.Retention {
				return nil
			}
			err = l.expireObject(ctx, root, key, metadata.LastModified, manager,
				&lifecycle.Held{Policy: policy, Revision: revisions[policy.ID]})
			if !errors.Is(err, errArchiveMetadata) {
				return err
			}
			if !metadataWarned {
				metadataWarned = true
				l.logLifecycle(slog.LevelWarn, "lifecycle: objects with metadata not archived for the policy, they stay in the store", err,
					adapters.Field{Key: fieldKey, Value: key}, adapters.Field{Key: "policy_id", Value: policy.ID})
			}
			return nil
		}
		var unread *policyReadError
		var unlocked *storeLockError
		var noReadBack *noReadBackError
		err := l.walkReadable(ctx, root, unreadDir, walkFn)
		switch {
		case ctx.Err() != nil:
			return
		case errors.As(err, &unread):
			l.logLifecycle(slog.LevelError, "lifecycle: reading policies failed", unread.err)
			return
		case errors.As(err, &unlocked) && errors.Is(err, errArchiveBusy):
			archivesStopped = true
			l.logLifecycle(slog.LevelError, "lifecycle: expired objects not archived, another archive is under way", unlocked.err,
				adapters.Field{Key: fieldKey, Value: unlocked.key})
		case errors.Is(err, errArchivePrefix):
			archivesStopped = true
			l.logLifecycle(slog.LevelError, "lifecycle: expired objects not archived, the archive ID of the store cannot be used", err)
		case errors.As(err, &unlocked):
			l.logLifecycle(slog.LevelError, "lifecycle: expired objects kept, the store lock was not obtained", unlocked.err,
				adapters.Field{Key: fieldKey, Value: unlocked.key})
			return
		case errors.As(err, &noReadBack), errors.Is(err, errNoArchiveDestination), errors.Is(err, errArchiveToSelf),
			errors.Is(err, errArchiveUnknown):
			// The policy got this destination, or lost its own, after the
			// pass began, or the first copy showed that it is unknown.
			l.logNoReadBack(policy.ID, err)
		case err != nil && !errors.Is(err, errPolicyChanged):
			l.logLifecycle(slog.LevelError, "lifecycle: the objects of the policy were not all looked at", err,
				adapters.Field{Key: "policy_id", Value: policy.ID})
		}
	}
	if len(unreadErrs) > 0 {
		l.logLifecycle(slog.LevelError, "lifecycle: the pass is not complete, it could not read every directory", errors.Join(unreadErrs...))
	}
}

// walkReadable is walkObjects for a pass: it visits the same objects, but a
// directory that cannot be read does not end it. unread gets that directory with
// the error, and the walk goes on with what else there is.
func (l *Local) walkReadable(ctx context.Context, root *os.Root, unread func(dir string, err error), fn func(name string, d fs.DirEntry) error) error {
	return l.walkEntries(ctx, root, "", func(dir string, err error) error {
		unread(dir, err)
		return nil
	}, fn)
}

// expireObject applies policy's action to key, judged expired at age
// judged. It re-reads the object's age under the key's write lock and the
// exclusive store lock, and does nothing when the object changed since the
// judgement: a replacement written after the decision is never deleted or
// archived. The policy is looked up again too, and the removal holds it as
// whileHeld describes: the error ends the walk when the manager no longer holds
// it, or cannot tell.
//
// The key lock belongs to this Local. The store lock is taken after it: no
// other process, and no other Local on the same directory, publishes an object
// between the last look at the object's age and the delete. An error taking it
// ends the walk, and the object stays. The wait for either lock ends with ctx,
// so a worker that is stopped does not wait for a writer.
//
// A delete holds both locks to its end. An archive holds them twice for a
// moment, and not while the destination works; see archiveRevision.
func (l *Local) expireObject(ctx context.Context, root *os.Root, key string, judged time.Time, manager common.LifecycleManager, policy *lifecycle.Held) error {
	if l.afterJudge != nil {
		l.afterJudge(key)
	}
	unlockKey, err := l.keyMu.lockCtx(ctx, key)
	if err != nil {
		return err
	}
	unlock := sync.OnceFunc(unlockKey)
	defer unlock()

	info, err := root.Stat(rootName(key))
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	policies, err := holderOf(manager).Held(ctx)
	if err != nil {
		return &policyReadError{err: err}
	}
	held, ok := policyrev.Match(policies, policy, lifecycle.SameRule)
	if !ok {
		return errPolicyChanged
	}
	switch held.Policy.Action {
	case actionDelete:
		return l.expireLocked(ctx, key, judged, manager, &held)
	case actionArchive:
		if held.Policy.Destination == nil {
			return errNoArchiveDestination
		}
		// archiveRevision takes the key's lock itself.
		unlock()
		return l.expireToArchive(ctx, key, judged, manager, &held)
	}
	return nil
}

// expireLocked deletes key for policy if it is still the object judged and
// manager still holds policy. The caller holds the key's lock.
func (l *Local) expireLocked(ctx context.Context, key string, judged time.Time, manager common.LifecycleManager, policy *lifecycle.Held) error {
	release, err := lockStoreFile(l, ctx, true)
	if err != nil {
		return &storeLockError{key: key, err: err}
	}
	defer release()
	if l.underStoreLock != nil {
		l.underStoreLock(key)
	}
	err = l.checkRevision(key, judged)
	switch {
	case err == nil:
		return whileHeld(ctx, manager, []lifecycle.Held{*policy}, func() error {
			// Both locks are held: delete without taking them again.
			_ = l.deleteLocked(key)
			return nil
		})
	case !revisionGone(err):
		l.logUnknownAge(key, err)
	}
	return nil
}

// expireToArchive archives key for policy. An error it returns ends the walk,
// except errArchiveMetadata, which the walk logs once for the policy. Another
// failure of this one object is logged here. The object stays for the next pass,
// also when the policy is removed or changed during the copy.
func (l *Local) expireToArchive(ctx context.Context, key string, judged time.Time, manager common.LifecycleManager, policy *lifecycle.Held) error {
	err := l.archiveRevision(ctx, key, judged, policy.Policy.Destination, func(remove func() error) error {
		return whileHeld(ctx, manager, []lifecycle.Held{*policy}, remove)
	})
	if err == nil || revisionGone(err) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var unlocked *storeLockError
	var noReadBack *noReadBackError
	var unreadable *sidecarError
	var unread *policyReadError
	switch {
	case errors.As(err, &unread), errors.Is(err, errPolicyChanged),
		errors.As(err, &unlocked), errors.As(err, &noReadBack), errors.Is(err, errArchiveToSelf), errors.Is(err, errArchiveUnknown),
		errors.Is(err, errArchivePrefix), errors.Is(err, errArchiveMetadata):
		return err
	case errors.As(err, &unreadable):
		l.logUnknownAge(key, err)
	default:
		l.logLifecycle(slog.LevelError, "lifecycle: object not archived, it stays in the store", err,
			adapters.Field{Key: fieldKey, Value: key}, adapters.Field{Key: "policy_id", Value: policy.Policy.ID})
	}
	return nil
}

// holderOf returns what holds the policies of manager. A manager that has no
// revisions to tell gets a plainHolder.
func holderOf(manager common.LifecycleManager) policyrev.Holder[common.LifecyclePolicy] {
	if holder := policyrev.Of[common.LifecyclePolicy](manager); holder != nil {
		return holder
	}
	return plainHolder{manager}
}

// plainHolder holds the policies of a manager without revisions, so an equal
// policy added again counts as the same one.
type plainHolder struct{ manager common.LifecycleManager }

// Held returns the policies with empty revisions.
func (h plainHolder) Held(context.Context) ([]lifecycle.Held, error) {
	policies, err := common.PoliciesToEnforce(h.manager)
	if err != nil {
		return nil, err
	}
	held := make([]lifecycle.Held, len(policies))
	for i := range policies {
		held[i].Policy = policies[i]
	}
	return held, nil
}

// WhileHeld checks right before act. A change can still fall between the two.
func (h plainHolder) WhileHeld(ctx context.Context, want []lifecycle.Held, act func()) (bool, error) {
	held, err := h.Held(ctx)
	if err != nil {
		return false, err
	}
	for i := range want {
		current, ok := policyrev.Match(held, &want[i], lifecycle.SameRule)
		if !ok || !sameDestination(current.Policy.Destination, want[i].Policy.Destination) {
			return false, nil
		}
	}
	act()
	return true, nil
}

// whileHeld calls remove, which removes an object the policies want authorize,
// if manager still holds them at the revisions the pass began with. It returns
// errPolicyChanged when manager does not, and a policyReadError when it cannot
// tell. Both passes come here for every removal, with the store lock held.
//
// The removal is part of the check: a policy change waits until remove is done,
// or is done before the check. Only a plainHolder cannot promise that. The wait
// for the policies ends with ctx, and nothing is removed once ctx has ended.
func whileHeld(ctx context.Context, manager common.LifecycleManager, want []lifecycle.Held, remove func() error) error {
	if len(want) == 0 && manager == nil {
		return remove()
	}
	var removed error
	held, err := holderOf(manager).WhileHeld(ctx, want, func() {
		if removed = ctx.Err(); removed == nil {
			removed = remove()
		}
	})
	switch {
	case err != nil:
		return &policyReadError{err: err}
	case !held:
		return errPolicyChanged
	}
	return removed
}

// sameDestination reports whether a and b are known to be one destination. Two
// values Go cannot compare are not, whatever their types.
func sameDestination(a, b common.Archiver) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable() && a == b
}

// archiveAuthority returns the policies that must still be held when key is
// removed after its copy. A pass names the one it archives for in ctx, and
// heldPolicy finds it. The answer is errPolicyChanged, before a copy is made,
// when the store holds no such policy or one that archives to another place. For
// any other caller it is every archive policy that covers key now, since the
// caller may act for one of them.
func (l *Local) archiveAuthority(ctx context.Context, key string) ([]lifecycle.Held, error) {
	if policy := lifecycle.AuthorizedBy(ctx); policy != nil {
		held, err := l.heldPolicy(ctx, policy)
		if err != nil {
			return nil, err
		}
		// Only a revision stands for the destination too.
		if policy.Revision == "" && !sameDestination(held.Policy.Destination, policy.Policy.Destination) {
			return nil, errPolicyChanged
		}
		return []lifecycle.Held{held}, nil
	}
	if l.lifecycleManager == nil {
		return nil, nil
	}
	policies, err := holderOf(l.lifecycleManager).Held(ctx)
	if err != nil {
		return nil, &policyReadError{err: err}
	}
	return slices.DeleteFunc(policies, func(p lifecycle.Held) bool {
		return p.Policy.Action != actionArchive || !strings.HasPrefix(key, p.Policy.Prefix)
	}), nil
}

// revisionGone reports whether err says that the object was replaced or
// removed since it was judged, which is not a failure of a pass.
func revisionGone(err error) bool {
	return errors.Is(err, common.ErrObjectChanged) || errors.Is(err, common.ErrKeyNotFound)
}

// archiveReadBack is an archive destination whose copies can be read again.
// Every common.Storage is one.
type archiveReadBack interface {
	GetWithContext(ctx context.Context, key string) (io.ReadCloser, error)
}

// noReadBackError reports an archive destination that cannot be read back. It
// wraps common.ErrNotSupported.
type noReadBackError struct{ destination string }

func (e *noReadBackError) Error() string {
	return fmt.Sprintf("%v: archive destination %s cannot be read back, so no copy in it can be verified",
		common.ErrNotSupported, e.destination)
}
func (e *noReadBackError) Unwrap() error { return common.ErrNotSupported }

// errArchiveToSelf reports an archive destination that is the store itself or a
// directory in it. The policies of the store would find the copy there: it would
// be archived again, or deleted when it is the only one.
var errArchiveToSelf = fmt.Errorf("%w: the archive destination is the store itself or a directory in it", common.ErrNotSupported)

// checkArchiveToSelf returns errArchiveToSelf when the objects of destination
// are in the directory of this store or in one below it. The answer is nil for a
// destination that localStoreOf finds no local store in: it may be one of a
// remote service, or a wrapper that does not tell what it forwards to. For such
// a destination copyApart waits for a store to report the copy. A local store
// whose directory cannot be opened is refused with the error of the opening: its
// objects may be anywhere. It is asked again at the next archive.
func (l *Local) checkArchiveToSelf(destination common.Archiver) error {
	other := localStoreOf(destination)
	if other == nil {
		return nil
	}
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	own, err := root.Stat(".")
	if err != nil {
		return err
	}
	same, err := other.isStoreDirectory(own)
	if err != nil {
		return err
	}
	if same {
		return errArchiveToSelf
	}
	inside, err := other.isStoreInside(own)
	if err != nil {
		return err
	}
	if inside {
		return errArchiveToSelf
	}
	return nil
}

// errStoreMoved reports a store whose path no longer leads to the directory the
// store has open, so nobody can say what that directory is in.
var errStoreMoved = fmt.Errorf("%w: the path of the store leads to another directory than the one it has open", common.ErrUnavailable)

// isStoreInside reports whether the directory that holds the objects of this
// store is somewhere below the directory that dir describes. It is false for
// that directory itself, which isStoreDirectory reports. For a store whose
// directory cannot be opened the error says why. Links in the path of the store
// are followed first, so the answer is about the place of the objects and not
// about the name the store was opened by. When the path leads to another
// directory by now, as after a change of a link in it, the error is
// errStoreMoved: the objects still go to the directory that was opened.
func (l *Local) isStoreInside(dir fs.FileInfo) (bool, error) {
	root, err := l.fsRoot()
	if err != nil {
		return false, err
	}
	opened, err := root.Stat(".")
	if err != nil {
		return false, err
	}
	return isBelow(l.GetPath(), opened, dir)
}

// isBelow reports whether the file or directory path is somewhere below the
// directory that dir describes. Links in path are followed first. The error is
// errStoreMoved when path does not lead to what opened describes.
func isBelow(path string, opened, dir fs.FileInfo) (bool, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return false, err
	}
	named, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !os.SameFile(named, opened) {
		return false, errStoreMoved
	}
	for parent := filepath.Dir(path); parent != path; parent = filepath.Dir(path) {
		path = parent
		above, err := os.Stat(path)
		if err != nil {
			return false, err
		}
		if os.SameFile(above, dir) {
			return true, nil
		}
	}
	return false, nil
}

// errCopyInStore reports a copy whose place at the destination is in the store
// that archives, as behind a link in the destination. The policies of the store
// would find it there. That is so for this object only: the place of another
// copy can be elsewhere. The source stays.
var errCopyInStore = errors.New("the place of the archived copy is in the store itself")

// checkCopyPlace returns errCopyInStore when what this store has under name, a
// path below its root, is in the directory of source or in one below it. Links
// are followed. Where there is nothing under name yet, the answer is about the
// closest directory above it that is there.
func (l *Local) checkCopyPlace(source *Local, name string) error {
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	sourceRoot, err := source.fsRoot()
	if err != nil {
		return err
	}
	own, err := sourceRoot.Stat(".")
	if err != nil {
		return err
	}
	for {
		inside := false
		there, err := root.Stat(name)
		if err == nil {
			inside = os.SameFile(there, own)
		}
		if err == nil && !inside {
			inside, err = isBelow(filepath.Join(l.GetPath(), name), there, own)
		}
		missing := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
		switch {
		case inside:
			return errCopyInStore
		case !missing || name == ".":
			return err
		}
		name = filepath.Dir(name)
	}
}

// checkStoredCopy is checkCopyPlace for the object this store has under name,
// with the file of its metadata.
func (l *Local) checkStoredCopy(source *Local, name string) error {
	for _, file := range []string{rootName(name), rootName(name) + metadataSuffix} {
		if err := l.checkCopyPlace(source, file); err != nil {
			return err
		}
	}
	return nil
}

// archiveReadBackOf returns the read side of destination for an archive that
// removes the source. The error is a noReadBackError or errArchiveToSelf when
// no object may be archived to destination.
func (l *Local) archiveReadBackOf(destination common.Archiver) (archiveReadBack, error) {
	if err := l.checkArchiveToSelf(destination); err != nil {
		return nil, err
	}
	return readBackOf(destination)
}

// readBackOf returns the read side of destination, or a noReadBackError.
func readBackOf(destination common.Archiver) (archiveReadBack, error) {
	readBack, ok := destination.(archiveReadBack)
	if !ok {
		return nil, &noReadBackError{destination: fmt.Sprintf("%T", destination)}
	}
	return readBack, nil
}

// metadataWriter is an archive destination that stores metadata with an object.
// Every common.Storage is one.
type metadataWriter interface {
	PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error
}

// metadataReader is an archive destination that gives back the metadata of an
// object. Every common.Storage is one.
type metadataReader interface {
	GetMetadata(ctx context.Context, key string) (*common.Metadata, error)
}

const (
	// atRestAlgorithm and atRestKeyID are the custom entries that name the
	// algorithm and the key this store encrypts a file with. They say nothing
	// about the bytes a reader gets. Another entry that starts like them belongs
	// to the user.
	atRestAlgorithm = "at_rest_encryption_algorithm"
	atRestKeyID     = "at_rest_encryption_key_id"
	// encryptionPrefix starts the custom entries of common.NewEncryptedStorage,
	// which finds them by their exact names.
	encryptionPrefix = "encryption_"
	// encryptionKeyID names the key that decrypts the object. Without it the
	// object is lost when the default key changes.
	encryptionKeyID = encryptionPrefix + "key_id"
)

// archivedMetadata returns the part of an object's metadata that goes with its
// archived copy. The two at-rest entries stay out: the copy is sent decrypted,
// and the destination records its own.
func archivedMetadata(metadata *common.Metadata) *common.Metadata {
	archived := &common.Metadata{
		ContentType:     metadata.ContentType,
		ContentEncoding: metadata.ContentEncoding,
		Custom:          make(map[string]string, len(metadata.Custom)),
	}
	for name, value := range metadata.Custom {
		if name != atRestAlgorithm && name != atRestKeyID {
			archived.Custom[name] = value
		}
	}
	return archived
}

// errNoArchiveDestination is why the pass leaves out an archive policy that has
// no destination.
var errNoArchiveDestination = fmt.Errorf("%w: the archive policy has no destination", common.ErrNotSupported)

// logNoReadBack reports an archive policy the pass leaves out, because it has
// no destination, one that cannot be read back, one that does not show that it
// is another store, or the store itself.
func (l *Local) logNoReadBack(policyID string, err error) {
	l.logLifecycle(slog.LevelWarn, "lifecycle: archive policy left out, its objects stay in the store", err,
		adapters.Field{Key: "policy_id", Value: policyID})
}

// errArchiveNotVerified reports a copy that was not read back as it was sent.
// The source stays.
var errArchiveNotVerified = errors.New("archived copy not verified")

// errArchiveMetadata reports an object that was not copied, because the
// destination cannot store its metadata and give it back. It is the answer for
// this object only: the destination takes objects without metadata. The source
// stays.
var errArchiveMetadata = errors.New("archive destination cannot keep the metadata")

// errArchiveCopyFailed reports a destination that took no copy, for a reason
// copyError does not wrap. The source stays.
var errArchiveCopyFailed = errors.New("archive copy failed")

// contextReader reads from r until ctx ends, and returns the context's error
// from then on. An error of r stays too, so a caller that reads on after one
// never takes the rest for the end of the data.
type contextReader struct {
	ctx context.Context
	r   io.Reader
	err error
}

// Read implements io.Reader.
func (c *contextReader) Read(p []byte) (int, error) {
	if c.err == nil {
		c.err = c.ctx.Err()
	}
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.r.Read(p)
	c.err = err
	return n, err
}

// ArchiveIfUnmodified moves key to destination if its LastModified still
// equals lastModified: it copies the object with its metadata to the store's
// own prefix at the destination, <archive ID>/<key> or for a long key, or one
// that a file system may take for another, the name archiveName tells, reads
// the copy back, and removes the object only when both have the same SHA-256 and the destination
// still has the content type, the content encoding and the custom metadata. A
// destination that cannot store metadata and give it back takes only objects
// without any, since the source is the last place that has it. An object
// encrypted at rest with a key this store does not have is not copied, since its
// file is not its content. It returns an error that wraps
// common.ErrObjectChanged when the object was replaced or updated since,
// common.ErrKeyNotFound when it is gone, and common.ErrNotSupported when
// destination cannot be read back or is this store, or the platform has no
// store lock; nothing is copied then. Nothing is copied either when a link in
// the destination leads the copy back into this store. The error wraps common.ErrNotSupported
// too, after a copy, when destination is of a type this module does not know and
// no other local store reported that it took the copy: it may be a directory of
// this store. After any error the object stays.
//
// While the destination works only the archive lock is held, which keeps other
// archives of the store waiting and nothing else. When another archive keeps
// it past storeLockWait the error wraps common.ErrUnavailable and nothing is
// copied; the same when the store's archive ID cannot be read or made. An
// object replaced during the copy stays, the destination holds the
// revision named by lastModified, and the call returns nil.
//
// The object stays and the call returns an error when the policy a lifecycle
// pass calls it for was removed or changed before the removal, or the policies
// cannot be read again. When that was so before the copy, nothing is copied. A
// caller that is no pass may act for any archive policy that covers key, so for
// it none of them may change during the copy.
func (l *Local) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination common.Archiver) error {
	if err := l.validateKey(key); err != nil {
		return err
	}
	if destination == nil {
		return common.ErrArchiveDestinationNil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	authority, err := l.archiveAuthority(ctx, key)
	if err != nil {
		return err
	}
	return l.archiveRevision(ctx, key, lastModified, destination, func(remove func() error) error {
		return whileHeld(ctx, l.lifecycleManager, authority, remove)
	})
}

// archiveIDName is the file in the store's root that holds the store's archive
// ID: archiveIDLength characters of the alphabet of rand.Text and a line end.
// TempFilePrefix reserves the name.
const (
	archiveIDName     = common.TempFilePrefix + "objstore-archive-id"
	archiveIDLength   = 26
	archiveIDAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
)

var (
	// errArchivePrefix is why a store without a readable archive ID archives
	// nothing: under another name the copy could replace that of another store.
	errArchivePrefix = fmt.Errorf("%w: the store has no archive prefix", common.ErrUnavailable)
	// errNoArchiveID reports an archive ID file with other content.
	errNoArchiveID = errors.New("the file does not hold an archive ID")
)

const (
	// longKeyMarker starts the last part of the name of a copy whose key is not
	// in its name. The SHA-256 of the key follows, in hexadecimal.
	longKeyMarker = "long-key-sha256-"
	// keyEntry is the custom entry that holds the key of a copy whose name may
	// not tell it. It is base64, since a key may have characters that no
	// metadata value may have and that some destinations change.
	keyEntry = "archived_key_base64"
	// keyEntryRoom is how many bytes the custom metadata of a copy may have with
	// keyEntry in it. It is the least that a backend takes, that of S3.
	keyEntryRoom = 2048
	// keyRecordSuffix ends the name of the object that holds the key where the
	// metadata has no room for keyEntry, see keyRecordName.
	keyRecordSuffix = ".key"
	// foldedKeyMarker starts the directory of a copy whose key a destination
	// may take for another key, see mayFold. The SHA-256 of the key follows, in
	// hexadecimal, and the rest of the name is the key as the destination spells
	// it.
	foldedKeyMarker = "key-sha256-"
)

// mayFold reports whether a destination may take key for another key: file
// systems ignore the case of letters, compose or decompose characters, drop
// the dots and spaces at the end of a path component, take a backslash for '/',
// read a name with '~' as the short form of another, and read "a:" and
// "a::$data" as "a". How they do it differs, and so do their versions of
// Unicode, so this asks no table and no destination: only a key in ASCII
// without capital letters and without the rest is safe. Two different safe keys
// stay different in every such file system. A key that starts like the
// directory of a copy is not safe either.
func mayFold(key string) bool {
	if strings.HasPrefix(key, foldedKeyMarker) || strings.ContainsAny(key, `\~`) || strings.Contains(key, ":$") {
		return true
	}
	for _, r := range key {
		if r >= utf8.RuneSelf || 'A' <= r && r <= 'Z' {
			return true
		}
	}
	for part := range strings.SplitSeq(key, "/") {
		if strings.TrimRight(part, ". :") != part {
			return true
		}
	}
	return false
}

// archivedByDigest reports whether the copy of key gets the digest of key in its
// name in place of key. That is so when the name with key in it is longer than
// a key may be, and for each key that starts like such a name, so
// that no key can have the name of the copy of another.
func archivedByDigest(key string) bool {
	length := archiveIDLength + len("/") + len(key)
	if mayFold(key) {
		length += len(foldedKeyMarker) + hex.EncodedLen(sha256.Size) + len("/")
	}
	return length > common.MaxKeyLength ||
		strings.HasPrefix(strings.Map(foldToASCII, key), longKeyMarker)
}

// addKeyEntry adds keyEntry with key to the custom metadata of a copy. It
// reports false, and adds nothing, when that would take the metadata over a
// limit or touch an entry of the object: then keepKey stores the key.
func addKeyEntry(custom map[string]string, key string) bool {
	value := base64.StdEncoding.EncodeToString([]byte(key))
	if custom[keyEntry] == value {
		return true // of an object that was restored with the entry
	}
	size := len(keyEntry) + len(value)
	for entry, own := range custom {
		// Some destinations take names that differ in case for one.
		if strings.EqualFold(entry, keyEntry) {
			return false
		}
		size += len(entry) + len(own)
	}
	if len(custom) >= common.MaxMetadataEntries || size > keyEntryRoom {
		return false
	}
	custom[keyEntry] = value
	return true
}

// archiveName returns the name at a destination of the copy of key: the store's
// archive ID, "/" and key. A key for which mayFold is true has a directory with
// its digest before it, so the names of two keys differ also where the keys do
// not. For archivedByDigest the digest of key takes its place. Both digests tell
// whether a key found for the copy is the right one, see nameTellsKey. A copy that cannot have
// this name at the destination gets another, see archiveCopy. Stores that archive equal
// keys to one destination so never replace one another's copies. The ID is made when the store has
// none. The file is read on every call, so the stores on one directory always
// agree. The caller holds the archive lock, which orders the making.
//
// The error wraps errArchivePrefix. A file with other content is left as it is:
// the ID it held may be needed to find the copies made so far.
func (l *Local) archiveName(key string) (string, error) {
	id, err := l.archiveID()
	if err != nil {
		// The cause is in the message only: it says nothing about the object.
		return "", fmt.Errorf("%w: %s: %v", errArchivePrefix, archiveIDName, err)
	}
	if archivedByDigest(key) || mayFold(key) {
		return nameByDigest(id, key), nil
	}
	return id + "/" + key, nil
}

// nameByDigest returns the name below the archive ID id that only the copy of
// key can have, and that no other copy can be above or below of: a directory
// with the digest of key, and key in it. Where that is too long, or for
// archivedByDigest, the digest is the whole name.
func nameByDigest(id, key string) string {
	digest := sha256.Sum256([]byte(key))
	name := fmt.Sprintf("%s/%s%x/%s", id, foldedKeyMarker, digest, key)
	if archivedByDigest(key) || len(name) > common.MaxKeyLength {
		return fmt.Sprintf("%s/%s%x", id, longKeyMarker, digest)
	}
	return name
}

// keyRecordName returns the name below the archive ID id of the object that
// holds key itself, all its bytes and nothing else. No copy has this name or one
// below it: a key that starts with foldedKeyMarker is copied under its digest.
func keyRecordName(id, key string) string {
	return fmt.Sprintf("%s/%s%x%s", id, foldedKeyMarker, sha256.Sum256([]byte(key)), keyRecordSuffix)
}

// nameTellsKey reports whether the key of a copy can be read from its name, also
// from the name a destination lists. A name with the digest alone does not tell
// it. Nor does one with a key for which mayFold is true: a destination may take
// the name as it was given and list it in another spelling.
func nameTellsKey(key, name string) bool {
	// No key that is in the name of its copy starts like this.
	return !strings.HasPrefix(name[archiveIDLength+len("/"):], longKeyMarker) && !mayFold(key)
}

// copyMetadata returns the metadata the copy of key gets under name, from that
// of the source, and whether the name or the metadata tells the key. A copy
// whose name does not tell it gets it as an entry, if destination keeps metadata
// and addKeyEntry finds room. Otherwise the key needs a record, see keepKey.
func copyMetadata(key, name string, source *common.Metadata, destination common.Archiver) (metadata *common.Metadata, tellsKey bool) {
	metadata = archivedMetadata(source)
	if nameTellsKey(key, name) {
		return metadata, true
	}
	_, writes := destination.(metadataWriter)
	_, reads := destination.(metadataReader)
	return metadata, writes && reads && addKeyEntry(metadata.Custom, key)
}

// keepKey makes sure that the key of the copy under name can be found at
// destination. When neither the name nor the metadata of the copy tells it, the
// key is stored as an object of its own, see keyRecordName, and read back. The
// source may be removed only after nil. The caller has made the copy, so it is
// known that destination is not this store.
func (l *Local) keepKey(ctx context.Context, key, name string, source *common.Metadata, destination common.Archiver, readBack archiveReadBack) error {
	if _, tellsKey := copyMetadata(key, name, source, destination); tellsKey {
		return nil
	}
	record := keyRecordName(name[:archiveIDLength], key)
	want := sha256.Sum256([]byte(key))
	readBackRecord := func() error {
		stored := sha256.New()
		if err := readCopy(ctx, record, readBack, stored); err != nil {
			// The cause is in the message only, as for the copy.
			return fmt.Errorf("%w: %s: reading the record of its key back: %v", errArchiveNotVerified, key, err)
		}
		if !bytes.Equal(stored.Sum(nil), want[:]) {
			return fmt.Errorf("%w: %s: the record of its key has other content", errArchiveNotVerified, key)
		}
		if store := localStoreOf(destination); store != nil {
			return store.checkStoredCopy(l, record)
		}
		return nil
	}
	// An earlier archive of the key may have left the record.
	if readBackRecord() == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var err error
	if writer, ok := destination.(metadataWriter); ok {
		err = writer.PutWithMetadata(ctx, record, strings.NewReader(key), &common.Metadata{})
	} else {
		err = destination.Put(record, strings.NewReader(key))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return copyError(key, err)
	}
	if err := readBackRecord(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return nil
}

// archiveID returns the ID archiveIDName holds, and makes one when there is no
// such file.
func (l *Local) archiveID() (string, error) {
	root, err := l.fsRoot()
	if err != nil {
		return "", err
	}
	file, err := root.Open(archiveIDName)
	if errors.Is(err, fs.ErrNotExist) {
		return l.makeArchiveID(root)
	}
	if err != nil {
		return "", err
	}
	// One byte more than the content shows a file that is too long.
	content, err := io.ReadAll(io.LimitReader(file, archiveIDLength+2))
	if err := errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	id, ended := strings.CutSuffix(string(content), "\n")
	if !ended || len(id) != archiveIDLength || strings.Trim(id, archiveIDAlphabet) != "" {
		return "", errNoArchiveID
	}
	return id, nil
}

// makeArchiveID writes a new archive ID to archiveIDName and returns it.
func (l *Local) makeArchiveID(root *os.Root) (string, error) {
	id := rand.Text()
	staged, err := stageFile(root, &l.pruneMu, archiveIDName, 0600, false, func(w io.Writer) error {
		_, err := io.WriteString(w, id+"\n")
		return err
	})
	if err != nil {
		return "", err
	}
	if err := root.Rename(staged, archiveIDName); err != nil {
		return "", errors.Join(err, root.Remove(staged))
	}
	return id, syncRenamed(root, archiveIDName)
}

// archiveRevision archives the revision of key last modified at judged. The
// archive lock is held throughout, so the copy cannot end after a later
// archive has copied a replacement and removed it here. An error taking it is
// a storeLockError. The copy goes under archiveName; without that name nothing
// is copied. The key's lock and the exclusive store lock are held to
// open that revision, and again to remove it, but not in between. Writers
// publish by rename, so the open file is the judged revision whatever is
// written to key meanwhile.
//
// whileAllowed gets the removal, after the copy, and makes it if the policy is
// still held; see whileHeld. Its error is returned and the object stays. So it
// does when the copy that was read back is not at the destination at that moment,
// or not outside the store, see copyFiles. The writers of the copy's name wait
// from before that check until the source is removed.
func (l *Local) archiveRevision(ctx context.Context, key string, judged time.Time, destination common.Archiver, whileAllowed func(remove func() error) error) error {
	readBack, err := l.archiveReadBackOf(destination)
	if err != nil {
		return err
	}
	release, err := lockArchiveFile(l, ctx)
	if err != nil {
		return &storeLockError{key: key, err: err}
	}
	defer release()
	name, err := l.archiveName(key)
	if err != nil {
		return err
	}

	file, metadata, err := l.openRevision(ctx, key, judged)
	if err != nil {
		return err
	}
	// The file stays open until the source is removed or kept: its inode
	// cannot pass to another file, so os.SameFile is exact.
	defer func() { _ = file.Close() }()
	if l.afterArchiveOpen != nil {
		l.afterArchiveOpen(key)
	}

	copies := &copyFiles{}
	defer copies.close()
	err = l.archiveCopy(context.WithValue(ctx, copyFilesKey{}, copies), key, name, file, metadata, destination, readBack)
	if err != nil {
		return err
	}
	// A wrapper the pass is over may read its policies from this store, so only the
	// archive lock is held.
	if err := lifecycle.StillGiven(ctx, l); err != nil {
		return keptError(key, err)
	}
	return l.removeRevision(ctx, key, judged, file, func(remove func() error) error {
		if err := copies.check(l, key); err != nil {
			return err
		}
		unlock, err := copies.lock(ctx, key)
		if err != nil {
			return err
		}
		defer unlock()
		return whileAllowed(func() error {
			if err := copies.check(l, key); err != nil {
				return err
			}
			return remove()
		})
	})
}

// lockRevision takes the key's lock and then the exclusive store lock. An
// error taking the store lock is a storeLockError.
func (l *Local) lockRevision(ctx context.Context, key string) (release func(), err error) {
	unlock, err := l.keyMu.lockCtx(ctx, key)
	if err != nil {
		return nil, err
	}
	releaseStore, err := lockStoreFile(l, ctx, true)
	if err != nil {
		unlock()
		return nil, &storeLockError{key: key, err: err}
	}
	return func() {
		releaseStore()
		unlock()
	}, nil
}

// errAtRestKey reports an object that is encrypted at rest with a key this
// store does not have. Its file is not its content, so nothing is archived.
var errAtRestKey = errors.New("the at-rest encryption key of the object is not available")

// openRevision opens the data file of key if it is still the revision last
// modified at judged, and returns the metadata of that revision, with the
// at-rest entries that tell how to read the file. It is an error when the key
// leads to a policy file, see checkSourceFile.
func (l *Local) openRevision(ctx context.Context, key string, judged time.Time) (*os.File, *common.Metadata, error) {
	release, err := l.lockRevision(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	if l.underStoreLock != nil {
		l.underStoreLock(key)
	}
	if err := l.checkRevision(key, judged); err != nil {
		return nil, nil, err
	}
	metadata, err := l.loadMetadata(key)
	if errors.Is(err, common.ErrMetadataNotFound) {
		// An object without a sidecar has no metadata to lose.
		metadata, err = &common.Metadata{}, nil
	}
	if err != nil {
		return nil, nil, &sidecarError{err: err}
	}
	root, err := l.fsRoot()
	if err != nil {
		return nil, nil, err
	}
	file, err := root.Open(rootName(key))
	if err != nil {
		return nil, nil, err
	}
	if err := l.checkSourceFile(root, key, file); err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return file, metadata, nil
}

// maxFileLinks is how many links followFileLinks follows from the name of a key.
const maxFileLinks = 40

// checkSourceFile returns an error when file, which was opened for key, is a
// policy file: in a directory that got the files of a policy since the key was
// judged, or one that the name of the key is a link to. It is asked after the
// open, so what the name leads to later does not matter.
func (l *Local) checkSourceFile(root *os.Root, key string, file *os.File) error {
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	named, err := l.followFileLinks(root, key)
	if err != nil {
		return err
	}
	if !os.SameFile(named, opened) {
		return fmt.Errorf("%w: %s", common.ErrObjectChanged, key)
	}
	return nil
}

// followFileLinks follows the links in the last part of key's name and returns
// what is at the end. It is an error when the name, or that of one of the links,
// is the place of a policy file.
func (l *Local) followFileLinks(root *os.Root, key string) (fs.FileInfo, error) {
	dirs, err := policyDirs(root)
	if err != nil {
		return nil, err
	}
	// The root resolves the links in the directory. Only those in the last part
	// are followed here, without a filepath.Clean, which takes ".." for the
	// parent of a link and not of the directory it leads to.
	name := rootName(key)
	for range maxFileLinks {
		dir, base := ".", name
		if i := strings.LastIndexByte(name, filepath.Separator); i >= 0 {
			dir, base = name[:i], name[i+1:]
		}
		in, err := root.Stat(dir)
		if err != nil {
			return nil, err
		}
		if l.isPolicyPlace(root, dirs, in, base) {
			return nil, policyAliasError(key)
		}
		info, err := root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			return info, nil
		}
		target, err := root.Readlink(name)
		if err != nil {
			return nil, err
		}
		name = dir + string(filepath.Separator) + filepath.FromSlash(target)
	}
	return nil, fmt.Errorf("%w: %s: too many links", common.ErrInvalidArgument, key)
}

// maxOpens is how often openObjectFile opens an object that is replaced each
// time before the file is checked.
const maxOpens = 100

// openObjectFile opens the data file of key for a reader. It returns an error
// when that is a policy file, see checkSourceFile. A file that was replaced or
// removed since it was opened cannot be checked by its name, so the one that is
// there now is opened.
func (l *Local) openObjectFile(root *os.Root, key string) (*os.File, error) {
	var replaced error
	for range maxOpens {
		file, err := root.Open(rootName(key))
		if err != nil {
			return nil, err
		}
		replaced = l.checkSourceFile(root, key, file)
		if replaced == nil {
			return file, nil
		}
		_ = file.Close()
		if !errors.Is(replaced, common.ErrObjectChanged) && !errors.Is(replaced, fs.ErrNotExist) {
			return nil, replaced
		}
	}
	return nil, replaced
}

// refusePolicyLink returns an error when the name of key is a link that leads to
// the place of a policy file. A link that leads nowhere is passed over: the
// caller reports that.
func (l *Local) refusePolicyLink(root *os.Root, key string) error {
	info, unread := root.Lstat(rootName(key))
	if unread != nil || info.Mode()&fs.ModeSymlink == 0 {
		return nil
	}
	if _, err := l.followFileLinks(root, key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// keptOpen is a file that its reader cannot close: Close does nothing, and
// the owner of the file closes it.
type keptOpen struct{ *os.File }

// Close implements io.Closer.
func (keptOpen) Close() error { return nil }

// errBodySeek reports a seek in the body of a copy to a place from which its
// SHA-256 cannot go on.
var errBodySeek = errors.New("the body of an archive copy can only be read again from its start")

// copyBody is the content of a revision for a destination to read. Its sum has
// the SHA-256 of what was read since the start.
type copyBody interface {
	io.Reader
	// readRest reads what the destination left, so that the sum has all of it.
	readRest() error
}

// streamedBody is a copyBody that can be read once.
type streamedBody struct {
	contextReader
	sum hash.Hash
}

// Read implements io.Reader.
func (b *streamedBody) Read(p []byte) (int, error) {
	n, err := b.contextReader.Read(p)
	b.sum.Write(p[:n])
	return n, err
}

func (b *streamedBody) readRest() error {
	_, err := io.Copy(io.Discard, b)
	return err
}

// rewindableBody is a copyBody that can also be read again from the start, for
// a destination that reads the content to sign it before it sends it. The
// source is always at offset read, the end of what the sum has.
type rewindableBody struct {
	streamedBody
	source io.Seeker
	size   int64
	read   int64
	// atEnd is set after a seek to the end, which only tells the size: nothing
	// can be read there, and the source stays where it is.
	atEnd bool
}

// newCopyBody returns the body that reads r, which nothing was read from, until
// ctx ends. It is an io.Seeker when r is one.
func newCopyBody(ctx context.Context, r io.Reader, sum hash.Hash) (copyBody, error) {
	streamed := streamedBody{contextReader: contextReader{ctx: ctx, r: r}, sum: sum}
	source, ok := r.(io.Seeker)
	if !ok {
		return &streamed, nil
	}
	size, err := source.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return &rewindableBody{streamedBody: streamed, source: source, size: size}, nil
}

// Read implements io.Reader.
func (b *rewindableBody) Read(p []byte) (int, error) {
	if b.atEnd {
		return 0, io.EOF
	}
	n, err := b.streamedBody.Read(p)
	b.read += int64(n)
	return n, err
}

// Seek implements io.Seeker for the start, where the sum starts again, for the
// end, and for the place the last read ended at. An error of a read stays, as
// contextReader tells.
func (b *rewindableBody) Seek(offset int64, whence int) (int64, error) {
	if b.err != nil && b.err != io.EOF {
		return 0, b.err
	}
	target := offset
	switch {
	case whence == io.SeekEnd, whence == io.SeekCurrent && b.atEnd:
		target += b.size
	case whence == io.SeekCurrent:
		target += b.read
	case whence != io.SeekStart:
		return 0, fmt.Errorf("%w: whence %d", errBodySeek, whence)
	}
	switch target {
	case b.read:
		b.atEnd = false
	case 0:
		if _, err := b.source.Seek(0, io.SeekStart); err != nil {
			b.err = err
			return 0, err
		}
		b.sum.Reset()
		b.read, b.err, b.atEnd = 0, nil, false
	case b.size:
		b.atEnd = true
	default:
		return 0, fmt.Errorf("%w: offset %d of %d", errBodySeek, target, b.size)
	}
	return target, nil
}

func (b *rewindableBody) readRest() error {
	b.atEnd = false
	_, err := io.Copy(io.Discard, b)
	return err
}

// refusedCopyError reports a destination that did not take a copy. cause is what
// the destination answered, which copyError may leave out of what it wraps.
type refusedCopyError struct{ err, cause error }

func (e *refusedCopyError) Error() string { return e.err.Error() }
func (e *refusedCopyError) Unwrap() error { return e.err }

// archiveCopy makes a verified copy of the open file, a revision of key with
// metadata, under name. A destination on a file system cannot have a file
// "reports" and another below "reports/", and the store may archive both keys,
// one after the other. The copy that comes second gets the name nameByDigest
// tells, and the first one stays as it is. A copy that is there already is not
// made again. The key of the copy is kept too, see keepKey.
func (l *Local) archiveCopy(ctx context.Context, key, name string, file *os.File, metadata *common.Metadata, destination common.Archiver, readBack archiveReadBack) error {
	second := nameByDigest(name[:archiveIDLength], key)
	if second == name || !hasOnlySecond(destination, name, second) {
		err := l.copyApart(ctx, key, name, file, metadata, destination, readBack)
		var refused *refusedCopyError
		if err == nil {
			return l.keepKey(ctx, key, name, metadata, destination, readBack)
		}
		if second == name || !errors.As(err, &refused) || !nameTaken(ctx, name, destination, refused.cause) {
			return err
		}
	}
	there, err := l.holdsCopy(ctx, key, second, file, metadata, destination, readBack)
	if err == nil && !there {
		err = l.copyApart(ctx, key, second, file, metadata, destination, readBack)
	}
	if err != nil {
		return err
	}
	return l.keepKey(ctx, key, second, metadata, destination, readBack)
}

// copyPlace is an object of a directory store that an archive wrote or read
// back: the copy, or the record of its key. Its files are open, so their inodes
// cannot pass to other files and os.SameFile is exact. A file that is nil was
// not there. They are opened before the object is read. Writers publish by
// rename, so what was read since is these files if the name still leads to them.
type copyPlace struct {
	store         *Local
	name          string
	data, sidecar *os.File
}

// openCopyPlace opens the files store has under name.
func openCopyPlace(store *Local, name string) (*copyPlace, error) {
	root, err := store.fsRoot()
	if err != nil {
		return nil, err
	}
	place := &copyPlace{store: store, name: name}
	for path, file := range map[string]**os.File{
		rootName(name):                  &place.data,
		rootName(name) + metadataSuffix: &place.sidecar,
	} {
		*file, err = root.Open(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			place.close()
			return nil, err
		}
	}
	return place, nil
}

func (p *copyPlace) close() {
	for _, file := range []*os.File{p.data, p.sidecar} {
		if file != nil {
			_ = file.Close()
		}
	}
}

// unchanged reports whether the name still leads to the files of p.
func (p *copyPlace) unchanged() (bool, error) {
	root, err := p.store.fsRoot()
	if err != nil {
		return false, err
	}
	if p.data == nil {
		return false, nil
	}
	same, err := isNamedFile(root, rootName(p.name), p.data)
	if err != nil || !same {
		return false, err
	}
	sidecar := rootName(p.name) + metadataSuffix
	if p.sidecar != nil {
		return isNamedFile(root, sidecar, p.sidecar)
	}
	_, err = root.Stat(sidecar)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// copyFiles are the objects in directory stores that one archive made and read
// back. The context of the archive carries it, so a store also adds to it behind
// a wrapper that does not tell what it wraps.
type copyFiles struct {
	mu sync.Mutex
	// read has the objects that were read back, each as the last read found it.
	read []*copyPlace
	// landed has the copies that a store wrote.
	landed []*copyPlace
	// err is why the files of an object could not be opened.
	err error
}

type copyFilesKey struct{}

// copyFilesOf returns what ctx carries, or nil, which keeps nothing.
func copyFilesOf(ctx context.Context) *copyFiles {
	files, ok := ctx.Value(copyFilesKey{}).(*copyFiles)
	if !ok {
		return nil
	}
	return files
}

// keepRead is called before store reads the object under name.
func (c *copyFiles) keepRead(store *Local, name string) {
	if c != nil {
		c.keep(&c.read, store, name)
	}
}

// keepLanded is called after store wrote the copy under name.
func (c *copyFiles) keepLanded(store *Local, name string) {
	if c != nil {
		c.keep(&c.landed, store, name)
	}
}

// keep puts the object into places, for the one of that name that is there.
func (c *copyFiles) keep(places *[]*copyPlace, store *Local, name string) {
	place, err := openCopyPlace(store, name)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.err = errors.Join(c.err, err)
		return
	}
	dropPlace(places, store, name)
	*places = append(*places, place)
}

// dropRead is called when store could not open the object under name. What a
// wrapper reads next is what counts.
func (c *copyFiles) dropRead(store *Local, name string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	dropPlace(&c.read, store, name)
}

// dropPlace closes and removes the object of store under name.
func dropPlace(places *[]*copyPlace, store *Local, name string) {
	*places = slices.DeleteFunc(*places, func(p *copyPlace) bool {
		dropped := p.store == store && p.name == name
		if dropped {
			p.close()
		}
		return dropped
	})
}

// all returns the places kept so far.
func (c *copyFiles) all() (read, landed []*copyPlace, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.read), slices.Clone(c.landed), c.err
}

func (c *copyFiles) close() {
	read, landed, _ := c.all()
	for _, place := range append(read, landed...) {
		place.close()
	}
}

// check is called right before key is removed from source, when its copies were
// read back. The error wraps errArchiveNotVerified when a name does not lead to
// the files that were read any more, and is errCopyInStore when a directory of
// the destination was moved since copyLanded looked, and a copy is in source now.
//
// A wrapper may give a copy another name after a store wrote it. The name it had
// may be free then, if the copy was read from a store under another one.
func (c *copyFiles) check(source *Local, key string) error {
	read, landed, err := c.all()
	if err != nil {
		return fmt.Errorf("%w: %s: opening the copy: %v", errArchiveNotVerified, key, err)
	}
	for i, place := range append(read, landed...) {
		there, err := place.store.hasObject(place.name)
		if err != nil {
			return fmt.Errorf("%w: %s: looking for the copy: %v", errArchiveNotVerified, key, err)
		}
		if !there && i >= len(read) && len(read) > 0 {
			continue
		}
		if !there {
			return fmt.Errorf("%w: %s: the copy is gone", errArchiveNotVerified, key)
		}
		if err := place.store.checkStoredCopy(source, place.name); err != nil {
			return err
		}
		same, err := place.unchanged()
		if err != nil {
			return fmt.Errorf("%w: %s: looking for the copy: %v", errArchiveNotVerified, key, err)
		}
		if !same {
			return fmt.Errorf("%w: %s: the copy was replaced", errArchiveNotVerified, key)
		}
	}
	return nil
}

// copyLockWait bounds the wait of lock. The caller keeps the writers of its own
// store waiting meanwhile, so it is much shorter than storeLockWait.
var copyLockWait = time.Second

// lock keeps every process from replacing or deleting the objects, until release
// is called. It takes the locks of lockToPublish in the stores that have them,
// once for each directory, while the caller has the store lock of the source. Of
// two stores that archive into each other each can have the lock the other waits
// for. The wait ends after copyLockWait with an error that wraps
// errArchiveNotVerified, and the source stays for the next pass.
//
// Where the platform has no lock nothing is locked, and check alone tells whether
// an object was replaced. No object is archived from a store there.
func (c *copyFiles) lock(ctx context.Context, key string) (release func(), err error) {
	read, landed, _ := c.all()
	var releases []func()
	unlock := func() {
		for _, r := range slices.Backward(releases) {
			r()
		}
	}
	waiting, cancel := context.WithTimeout(ctx, copyLockWait)
	defer cancel()
	defer func() {
		if err == nil {
			return
		}
		unlock()
		if ended := ctx.Err(); ended != nil {
			err = ended
			return
		}
		// The cause is in the message only, see copyError.
		err = fmt.Errorf("%w: %s: taking the locks of the destination: %v", errArchiveNotVerified, key, err)
	}()

	places := append(read, landed...)
	for len(places) > 0 {
		store := places[0].store
		root, err := store.fsRoot()
		if err != nil {
			return nil, err
		}
		own, err := root.Stat(".")
		if err != nil {
			return nil, err
		}
		var names []string
		var others []*copyPlace
		for _, place := range places {
			if place.store != store {
				placeRoot, err := place.store.fsRoot()
				if err != nil {
					return nil, err
				}
				dir, err := placeRoot.Stat(".")
				if err != nil {
					return nil, err
				}
				if !os.SameFile(own, dir) {
					others = append(others, place)
					continue
				}
			}
			names = append(names, publishLocksFor(root, place.name)...)
		}
		places = others

		releaseStore, err := lockStoreFile(store, waiting, false)
		if errors.Is(err, common.ErrNotSupported) {
			continue
		}
		if err != nil {
			return nil, err
		}
		releases = append(releases, releaseStore)
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			releaseName, err := lockFileBelow(waiting, root, name, true, time.Now().Add(copyLockWait), errPublishBusy)
			if err != nil {
				return nil, err
			}
			releases = append(releases, releaseName)
		}
	}
	return unlock, nil
}

// hasOnlySecond reports whether destination is a local store that has a copy
// under second and none under name. For another destination the answer would
// cost a request for each object, so there name is always tried first.
func hasOnlySecond(destination common.Archiver, name, second string) bool {
	store := localStoreOf(destination)
	if store == nil {
		return false
	}
	there, err := store.hasObject(second)
	if err != nil || !there {
		return false
	}
	first, err := store.hasObject(name)
	return err == nil && !first
}

// nameTaken reports whether destination refused a copy under name with cause
// because it has an object above or below that name. The error numbers are those
// of a file system. A destination behind a service does not hand them on, so it
// is asked to list these objects: a copy it refused is not read. One that has an
// object under name itself refused the copy for another reason.
func nameTaken(ctx context.Context, name string, destination common.Archiver, cause error) bool {
	for _, number := range []syscall.Errno{syscall.ENOTDIR, syscall.EISDIR, syscall.EEXIST} {
		if errors.Is(cause, number) {
			return true
		}
	}
	lister, ok := destination.(copyLister)
	if !ok || firstBelow(ctx, name, lister) == name {
		return false
	}
	if firstBelow(ctx, name+"/", lister) != "" {
		return true
	}
	for end := strings.LastIndexByte(name, '/'); end > archiveIDLength; end = strings.LastIndexByte(name[:end], '/') {
		if firstBelow(ctx, name[:end], lister) == name[:end] {
			return true
		}
	}
	return false
}

// copyLister is an archive destination that lists its objects. Every
// common.Storage is one.
type copyLister interface {
	ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error)
}

// firstBelow returns the first name with prefix that lister lists, or an empty
// name. An object named prefix comes before all others.
func firstBelow(ctx context.Context, prefix string, lister copyLister) string {
	listed, err := lister.ListWithOptions(ctx, &common.ListOptions{Prefix: prefix, MaxResults: 1})
	if err != nil || listed == nil || len(listed.Objects) == 0 {
		return ""
	}
	return listed.Objects[0].Key
}

// holdsCopy reports whether destination has the copy of the open file under name
// already, with the same content and metadata. The answer is false for a
// destination that isApart does not know: a copy it has may be in this store. An
// error is the end of ctx.
func (l *Local) holdsCopy(ctx context.Context, key, name string, file *os.File, metadata *common.Metadata, destination common.Archiver, readBack archiveReadBack) (bool, error) {
	sent, _ := copyMetadata(key, name, metadata, destination)
	if !isApart(destination) {
		return false, nil // only a copy on its way can show where it goes
	}
	if store := localStoreOf(destination); store != nil && store.checkStoredCopy(l, name) != nil {
		// The new copy replaces a link to a file. Behind a link to a directory
		// the destination refuses it.
		return false, ctx.Err()
	}
	// A copy that cannot be read is made again.
	if same, err := l.sameContent(ctx, key, file, metadata, name, readBack); err != nil || !same {
		return false, ctx.Err()
	}
	if reader, ok := destination.(metadataReader); ok {
		if !holdsMetadata(ctx, key, name, sent, reader) {
			return false, ctx.Err()
		}
	} else if hasMetadata(sent) {
		return false, nil
	}
	return true, nil
}

// holdsMetadata reports whether destination has sent for name, the copy of key,
// and nothing else that may be of an earlier revision. The entries an encrypted
// destination adds are its own.
func holdsMetadata(ctx context.Context, key, name string, sent *common.Metadata, destination metadataReader) bool {
	if verifyMetadata(ctx, key, name, sent, destination) != nil {
		return false
	}
	stored, err := destination.GetMetadata(ctx, name)
	if err != nil || stored == nil {
		return false
	}
	ofTheObject := func(metadata *common.Metadata) int {
		entries := archivedMetadata(metadata).Custom
		maps.DeleteFunc(entries, func(entry, _ string) bool { return strings.HasPrefix(entry, encryptionPrefix) })
		return len(entries)
	}
	return stored.ContentType == sent.ContentType && stored.ContentEncoding == sent.ContentEncoding &&
		ofTheObject(stored) == ofTheObject(sent)
}

// errArchiveNotApart reports a destination of which nobody can say whether it is
// the store itself or a directory in it. The source stays.
var errArchiveNotApart = errors.New("cannot tell the archive destination from the store itself")

// errArchiveUnknown is errArchiveNotApart for a destination that took a copy
// and did not show where it is. That is so for every object, so it wraps
// common.ErrNotSupported too, and a pass leaves the policy out.
var errArchiveUnknown = fmt.Errorf("%w: archive destination did not show that it is another store: %w",
	common.ErrNotSupported, errArchiveNotApart)

// archiveOrigin tells a Local that takes a copy which store the copy is from. It
// goes with the copy in the context and in the body, so it also gets through a
// wrapper that does not tell what it wraps. The Local compares the directories
// before it writes, and the archive reads here what it found.
type archiveOrigin struct {
	source *Local
	name   string // of the copy

	mu      sync.Mutex
	refused error
	stored  bool
	// files gets the copy when a store has written it.
	files *copyFiles
}

type archiveOriginKey struct{}

// newArchiveOrigin returns the origin of a copy that gets name, and a context
// that carries it.
func (l *Local) newArchiveOrigin(ctx context.Context, name string) (*archiveOrigin, context.Context) {
	origin := &archiveOrigin{source: l, name: name, files: copyFilesOf(ctx)}
	return origin, context.WithValue(ctx, archiveOriginKey{}, origin)
}

// archiveOriginOf returns the origin that ctx carries, or nil.
func archiveOriginOf(ctx context.Context) *archiveOrigin {
	if origin, ok := ctx.Value(archiveOriginKey{}).(*archiveOrigin); ok {
		return origin
	}
	return nil
}

// archiveOrigin returns the origin of the copy that is read from b, or nil.
func (b *streamedBody) archiveOrigin() *archiveOrigin {
	return archiveOriginOf(b.ctx)
}

// takeFromArchive is called before this store writes data under key. When data
// is a copy that an archive makes of an object in this directory, or in one
// above it, the error is errArchiveToSelf and nothing may be written. The same
// for errCopyInStore, when only the directory for key is in the store of the
// object. The origin is nil when data is no copy. copyLanded gets it once the
// object is written.
func (l *Local) takeFromArchive(ctx context.Context, key string, data io.Reader) (*archiveOrigin, error) {
	origin := archiveOriginOf(ctx)
	body, carries := data.(interface{ archiveOrigin() *archiveOrigin })
	if carries {
		origin = body.archiveOrigin()
	}
	if origin == nil {
		return nil, nil
	}
	err := origin.source.checkArchiveToSelf(l)
	if err == nil {
		err = l.checkCopyPlace(origin.source, filepath.Dir(rootName(key)))
	}
	if err != nil {
		origin.refuse(err)
		return nil, err
	}
	if !carries && key != origin.name {
		return nil, nil // something else that a wrapper writes with the copy
	}
	return origin, nil
}

// copyLanded is called after this store wrote the copy of origin under key. A
// directory can have been moved since takeFromArchive looked, so it looks again:
// the source may be removed only when the copy is outside its store.
func (l *Local) copyLanded(origin *archiveOrigin, key string) error {
	if origin == nil {
		return nil
	}
	if err := l.checkCopyPlace(origin.source, filepath.Dir(rootName(key))); err != nil {
		origin.refuse(err)
		return err
	}
	origin.files.keepLanded(l, key)
	origin.landed()
	return nil
}

// refuse records why a store does not take the copy.
func (o *archiveOrigin) refuse(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refused = err
}

// landed records that a store in another directory has the copy.
func (o *archiveOrigin) landed() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stored = true
}

// result returns the error of a store that refused the copy, and whether a store
// in another directory took it.
func (o *archiveOrigin) result() (apart bool, refused error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stored && o.refused == nil, o.refused
}

// apartBackends are the packages of the backends that keep no object in a
// directory of this machine.
var apartBackends = []string{"azure", "azurearchive", "gcs", "glacier", "memory", "s3"}

// isApart reports whether destination is known to be another store before
// anything is written to it: a Local, whose directory checkArchiveToSelf has
// compared, or a backend of this module that keeps its objects elsewhere, also
// in a wrapper of common.NewEncryptedStorage.
func isApart(destination common.Archiver) bool {
	if localStoreOf(destination) != nil {
		return true
	}
	packages := path.Dir(reflect.TypeFor[common.Metadata]().PkgPath())
	for v := any(destination); v != nil; v = wrappedstore.Of(v) {
		of := reflect.TypeOf(v)
		if of.Kind() == reflect.Pointer {
			of = of.Elem()
		}
		if dir, name := path.Split(of.PkgPath()); path.Clean(dir) == packages && slices.Contains(apartBackends, name) {
			return true
		}
	}
	return false
}

// copyApart is copyRevision for a destination that may forward to this store, or
// to a directory in it, without telling. The error is errArchiveToSelf when it
// does, and then nothing was written. It wraps errArchiveNotApart when nobody
// can tell where the copy went: the destination is none that isApart knows, and
// no other store reported that it took the copy. That the copy is not found in
// this store shows nothing, since a wrapper may change its name and its content.
// The copy stays where it is. The source may be removed only after nil, and when
// the copyFiles of ctx pass their check.
func (l *Local) copyApart(ctx context.Context, key, name string, file *os.File, metadata *common.Metadata, destination common.Archiver, readBack archiveReadBack) error {
	apart := isApart(destination)
	if !apart {
		if _, err := l.knownApart(ctx, key, name, readBack); err != nil {
			return err
		}
	}
	origin, copying := l.newArchiveOrigin(ctx, name)
	err := l.copyRevision(copying, key, name, file, metadata, destination, readBack)
	stored, refused := origin.result()
	if refused != nil {
		return refused
	}
	if err != nil {
		return err
	}
	if !apart && !stored {
		return fmt.Errorf("%w: %s: %T", errArchiveUnknown, key, destination)
	}
	return nil
}

// knownApart is called before a copy of key is written under name. It reports
// false when this store has no object of that name, so one that is there after
// the copy came with it. When the store has one, a copy would replace it if the
// destination is this store. Then the answer is true if the destination misses
// an object this store has, and otherwise the error wraps errArchiveNotApart.
// True does not say that the destination is outside this store: it may be a
// directory in it.
func (l *Local) knownApart(ctx context.Context, key, name string, readBack archiveReadBack) (bool, error) {
	there, err := l.hasObject(name)
	if err != nil {
		return false, fmt.Errorf("%w: %s: %v", errArchiveNotApart, key, err)
	}
	if !there {
		return false, nil
	}
	for _, own := range []string{name, key} {
		stored, err := readBack.GetWithContext(ctx, own)
		if ctx.Err() != nil {
			if err == nil {
				_ = stored.Close()
			}
			return false, ctx.Err()
		}
		if err == nil {
			_ = stored.Close()
			continue
		}
		// The second look excludes an object that was deleted meanwhile.
		if there, statErr := l.hasObject(own); errors.Is(err, common.ErrKeyNotFound) && statErr == nil && there {
			return true, nil
		}
	}
	return false, fmt.Errorf("%w: %s: both have an object %s", errArchiveNotApart, key, name)
}

// hasObject reports whether this store has a data file for key.
func (l *Local) hasObject(key string) (bool, error) {
	root, err := l.fsRoot()
	if err != nil {
		return false, err
	}
	info, err := root.Stat(rootName(key))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	return err == nil && info.Mode().IsRegular(), err
}

// sameContent reports whether store has the content of the open file, a revision
// of key with metadata, under name.
func (l *Local) sameContent(ctx context.Context, key string, file *os.File, metadata *common.Metadata, name string, store archiveReadBack) (bool, error) {
	stored := sha256.New()
	if err := readCopy(ctx, name, store, stored); err != nil {
		return false, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	reader, err := l.revisionReader(ctx, key, keptOpen{file}, metadata)
	if err != nil {
		return false, err
	}
	own := sha256.New()
	_, err = io.Copy(own, &contextReader{ctx: ctx, r: reader})
	if err := errors.Join(err, reader.Close()); err != nil {
		return false, err
	}
	return bytes.Equal(own.Sum(nil), stored.Sum(nil)), nil
}

// copyRevision sends the open file and its metadata to destination under name,
// reads the copy back and compares the SHA-256 of both and the metadata.
// metadata is that of the source: the file is read with the key it records, and
// the entries about that key do not go to the destination; see copyMetadata.
// The error is a refusedCopyError when the destination did not take the copy.
// Its errors name the object by its key. It leaves the file open.
func (l *Local) copyRevision(ctx context.Context, key, name string, file *os.File, metadata *common.Metadata, destination common.Archiver, readBack archiveReadBack) error {
	writer, writes := destination.(metadataWriter)
	metadataBack, reads := destination.(metadataReader)
	recorded := metadata
	metadata, _ = copyMetadata(key, name, recorded, destination)
	if hasMetadata(metadata) && (!writes || !reads) {
		return fmt.Errorf("%w: %s: destination %T has no calls that store metadata and give it back",
			errArchiveMetadata, key, destination)
	}

	// The file may have been read before, for a copy under another name.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	reader, err := l.revisionReader(ctx, key, keptOpen{file}, recorded)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()

	sent := sha256.New()
	source, err := newCopyBody(ctx, reader, sent)
	if err != nil {
		return copyError(key, err)
	}
	if writes {
		// The destination may add entries of its own to what it is given.
		given := *metadata
		given.Custom = maps.Clone(metadata.Custom)
		err = writer.PutWithMetadata(ctx, name, source, &given)
	} else {
		err = destination.Put(name, source)
	}
	if err != nil && ctx.Err() == nil {
		return &refusedCopyError{err: copyError(key, err), cause: err}
	}
	if err == nil {
		// What Put left unread belongs to the revision: with it in the sum,
		// a destination that stopped early cannot match. A read error Put
		// did not report comes up here.
		err = source.readRest()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return copyError(key, err)
	}

	stored := sha256.New()
	err = readCopy(ctx, name, readBack, stored)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// The cause is in the message only: the destination's
		// common.ErrKeyNotFound says nothing about the source.
		return fmt.Errorf("%w: %s: reading it back: %v", errArchiveNotVerified, key, err)
	}
	if !bytes.Equal(sent.Sum(nil), stored.Sum(nil)) {
		return fmt.Errorf("%w: %s: its SHA-256 differs from that of the object", errArchiveNotVerified, key)
	}
	if !writes || !reads {
		return nil
	}
	return verifyMetadata(ctx, key, name, metadata, metadataBack)
}

// hasMetadata reports whether metadata has anything a destination must keep.
func hasMetadata(metadata *common.Metadata) bool {
	return metadata.ContentType != "" || metadata.ContentEncoding != "" || len(metadata.Custom) > 0
}

// verifyMetadata returns nil when the destination gives back the content type,
// the content encoding and every custom entry of sent for name, the copy of
// key. What sent leaves empty is not asked for: a destination may fill it in.
// Some destinations change the case of custom names, which is no loss, except
// for the encryption entries: their reader looks for the exact name.
func verifyMetadata(ctx context.Context, key, name string, sent *common.Metadata, destination metadataReader) error {
	if !hasMetadata(sent) {
		return nil
	}
	stored, err := destination.GetMetadata(ctx, name)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// As for the data, the cause is in the message only.
		return fmt.Errorf("%w: %s: reading its metadata back: %v", errArchiveNotVerified, key, err)
	}
	if stored == nil {
		stored = &common.Metadata{}
	}
	if sent.ContentType != "" && stored.ContentType != sent.ContentType {
		return fmt.Errorf("%w: %s: the destination has content type %q, not %q", errArchiveNotVerified, key, stored.ContentType, sent.ContentType)
	}
	if sent.ContentEncoding != "" && stored.ContentEncoding != sent.ContentEncoding {
		return fmt.Errorf("%w: %s: the destination has content encoding %q, not %q", errArchiveNotVerified, key, stored.ContentEncoding, sent.ContentEncoding)
	}
	if entry, lost := lostEntry(sent.Custom, stored.Custom); lost {
		return fmt.Errorf("%w: %s: the destination did not keep its metadata entry %q", errArchiveNotVerified, key, entry)
	}
	return nil
}

// lostEntry returns an entry of sent that is not in stored, and whether there is
// one. Names that differ in case are equal where verifyMetadata says so, but no
// entry of stored stands for two of sent: a destination that takes "Owner" and
// "owner" for one name has lost an entry, also when their values are equal.
func lostEntry(sent, stored map[string]string) (entry string, lost bool) {
	type folded struct{ name, value string }
	renamed := make(map[folded]int) // the entries of stored that no name of sent has
	for name, value := range stored {
		if _, ok := sent[name]; !ok {
			renamed[folded{strings.ToLower(name), value}]++
		}
	}
	for name, value := range sent {
		got, ok := stored[name]
		if ok && got == value {
			continue
		}
		in := folded{strings.ToLower(name), value}
		if ok || strings.HasPrefix(name, encryptionPrefix) || renamed[in] == 0 {
			return name, true
		}
		renamed[in]--
	}
	return "", false
}

// copyError reports a failed copy of key. It wraps err, except where err would
// be taken for an answer about the source or this store: that cause is in the
// message only.
func copyError(key string, err error) error {
	for _, answer := range []error{common.ErrObjectChanged, common.ErrKeyNotFound, common.ErrNotSupported, common.ErrUnavailable} {
		if errors.Is(err, answer) {
			return fmt.Errorf("%w: %s: %v", errArchiveCopyFailed, key, err)
		}
	}
	return fmt.Errorf("archiving %s: %w", key, err)
}

// readCopy writes what the destination stored under name to w, to the end.
func readCopy(ctx context.Context, name string, readBack archiveReadBack, w io.Writer) error {
	if store := localStoreOf(readBack); store != nil {
		// It may not hand on ctx, see Local.GetWithContext.
		copyFilesOf(ctx).keepRead(store, name)
	}
	stored, err := readBack.GetWithContext(ctx, name)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, &contextReader{ctx: ctx, r: stored})
	return errors.Join(err, stored.Close())
}

// removeRevision deletes key after its copy was verified, if its data file is
// still the open file and its age is still judged. Otherwise the store holds a
// replacement, which stays.
//
// whileAllowed makes the delete, with both locks held.
func (l *Local) removeRevision(ctx context.Context, key string, judged time.Time, file *os.File, whileAllowed func(remove func() error) error) error {
	release, err := l.lockRevision(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	if err := l.checkRevision(key, judged); err != nil {
		if revisionGone(err) {
			return nil
		}
		return err
	}
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	current, err := root.Stat(rootName(key))
	if err != nil {
		return err
	}
	if !os.SameFile(opened, current) {
		return nil
	}
	err = whileAllowed(func() error { return l.deleteLocked(key) })
	if errors.Is(err, lifecycle.ErrPolicyChanged) || errors.Is(err, lifecycle.ErrPolicyUnread) {
		return keptError(key, err)
	}
	return err
}

// keptError reports that key was not removed after its copy because of err, an
// answer about the policies.
func keptError(key string, err error) error {
	return fmt.Errorf("%s was copied and stays in the store: %w", key, err)
}
