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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	actionDelete  = "delete"
	actionArchive = "archive"
)

// LifecycleManager is an in-memory lifecycle manager for the local storage backend.
type LifecycleManager struct {
	policies map[string]common.LifecyclePolicy
	mutex    sync.RWMutex
	interval time.Duration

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
	if err := policy.ValidateRetention(); err != nil {
		return err
	}
	lm.mutex.Lock()
	defer lm.mutex.Unlock()
	lm.policies[policy.ID] = policy
	return nil
}

// RemovePolicy removes a lifecycle policy.
func (lm *LifecycleManager) RemovePolicy(id string) error {
	lm.mutex.Lock()
	defer lm.mutex.Unlock()
	delete(lm.policies, id)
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
var errPolicyChanged = errors.New("lifecycle policy removed or changed")

// policyReadError ends the whole pass: the policies could not be read again.
type policyReadError struct{ err error }

func (e *policyReadError) Error() string { return e.err.Error() }
func (e *policyReadError) Unwrap() error { return e.err }

// storeLockError ends the walk: the store lock was not obtained, so the
// expired object key stays.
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
	l.logLifecycle(slog.LevelWarn, "lifecycle: object skipped, its age is unknown", err, adapters.Field{Key: "key", Value: key})
}

// applyLifecycle drops uploads past their expiry and applies every policy
// the manager holds to the objects in the store. The pass ends when the
// policies cannot be read: without them no object is known to be expired. It
// ends as well when the store lock cannot be had: the pass waits for it once,
// not once per expired object, and the next pass starts over. Where the
// platform has no store lock, nothing is deleted and that is logged once.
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
	policies, err := manager.GetPolicies()
	if err != nil {
		l.logLifecycle(slog.LevelError, "lifecycle: reading policies failed", err)
		return
	}

	unsupportedLogged := false
	for _, policy := range common.EnforceablePolicies(ctx, policies) {
		// walkObjects visits only objects (no sidecars, temp files, staged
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
			return l.expireObject(ctx, root, key, metadata.LastModified, manager, &policy)
		}
		// A walk that failed to read a directory leaves its objects for the
		// next pass.
		var unread *policyReadError
		var unlocked *storeLockError
		err := l.walkObjects(ctx, root, walkFn)
		switch {
		case ctx.Err() != nil:
			return
		case errors.As(err, &unread):
			l.logLifecycle(slog.LevelError, "lifecycle: reading policies failed", unread.err)
			return
		case errors.As(err, &unlocked):
			unsupported := errors.Is(err, common.ErrNotSupported)
			if !unsupported || !unsupportedLogged {
				l.logLifecycle(slog.LevelError, "lifecycle: expired objects kept, the store lock was not obtained", unlocked.err,
					adapters.Field{Key: "key", Value: unlocked.key})
			}
			if !unsupported {
				return
			}
			// Only deleting needs the lock; a policy that archives
			// still runs.
			unsupportedLogged = true
		}
	}
}

// expireObject applies policy's action to key, judged expired at age
// judged. It holds the key's write lock and re-reads the object's age
// under it, and does nothing when the object changed since the judgement:
// a replacement written after the decision is never deleted or archived.
// The policy is looked up again under the lock too: the error ends the walk
// when the manager no longer holds it, or cannot tell.
//
// The key lock belongs to this Local. To delete, the exclusive store lock is
// taken after it, for the last look at the object's age and the delete: no
// other process, and no other Local on the same directory, publishes an object
// in between. An error taking it ends the walk, and the object stays.
//
// Archiving does not take the store lock: it copies the object and keeps it.
func (l *Local) expireObject(ctx context.Context, root *os.Root, key string, judged time.Time, manager common.LifecycleManager, policy *common.LifecyclePolicy) error {
	if l.afterJudge != nil {
		l.afterJudge(key)
	}
	unlock := l.keyMu.lock(key)
	defer unlock()

	info, err := root.Stat(rootName(key))
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	held, ok, err := common.CurrentPolicy(manager, policy)
	if err != nil {
		return &policyReadError{err: err}
	}
	if !ok {
		return errPolicyChanged
	}
	if held.Action == actionDelete {
		release, err := lockStoreFile(l, ctx, true)
		if err != nil {
			return &storeLockError{key: key, err: err}
		}
		defer release()
		if l.underStoreLock != nil {
			l.underStoreLock(key)
		}
	}
	// The data file is stat'ed again after the sidecar is read, as the last
	// step before the action.
	current, err := l.objectMetadata(filepath.FromSlash(key), func() (fs.FileInfo, error) {
		return root.Stat(rootName(key))
	})
	if err != nil {
		l.logUnknownAge(key, err)
		return nil
	}
	if current == nil || !current.LastModified.Equal(judged) {
		return nil
	}
	switch held.Action {
	case actionDelete:
		// Both locks are held: delete without taking them again.
		_ = l.deleteLocked(key)
	case actionArchive:
		if held.Destination != nil {
			_ = l.Archive(key, held.Destination)
		}
	}
	return nil
}
