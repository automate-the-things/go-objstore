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

package replication

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

var (
	// ErrUnsupportedReplicationMode is returned when an unsupported replication mode is specified.
	ErrUnsupportedReplicationMode = errors.New("unsupported replication mode")
	// ErrChangeLogRenameReopen is returned when both rename and reopen fail during changelog rotation.
	ErrChangeLogRenameReopen = errors.New("failed to rename and failed to reopen")
	// ErrChangeLogClosed is returned when an operation is attempted on a closed changelog.
	ErrChangeLogClosed = errors.New("change log is closed")
	// ErrWorkerPoolShutdown is returned when work is submitted to a shutdown pool.
	ErrWorkerPoolShutdown = errors.New("worker pool is shutting down")
	// ErrWorkerPoolCancelled is returned when work is submitted but context is cancelled.
	ErrWorkerPoolCancelled = errors.New("worker pool context cancelled")
)

// Syncer handles synchronization of objects between source and destination backends.
const (
	backendLocal    = "local"
	operationPut    = "put"
	operationDelete = "delete"
)

type Syncer struct {
	policy   common.ReplicationPolicy
	source   common.Storage
	dest     common.Storage
	logger   adapters.Logger
	auditLog auditlog.AuditLogger
	metrics  *ReplicationMetrics

	// openSource opens the directory of a local source. It is nil when the source has none.
	openSource func() (*os.Root, error)

	// removedEntries are the metadata entries of the encryption layers that the source takes
	// off the content it hands out.
	removedEntries []string
}

// NewSyncer creates a new Syncer with proper encryption wrapping based on the policy.
// It handles three-layer encryption:
// - Layer 1: Backend at-rest encryption (for local backends)
// - Layer 2: Source DEK (client-side encryption)
// - Layer 3: Destination DEK (client-side encryption)
// Each layer that the policy enables needs a factory that yields an encrypter for the
// key of the policy, or for the default key of the factory when the policy names none.
// Without one, or when the policy enables a layer that the sync would not apply, the
// error is common.ErrInvalidArgument. The factory of a layer that is not enabled may
// be nil. The Syncer keeps the key it starts with.
func NewSyncer(
	policy common.ReplicationPolicy,
	backendFactory common.EncrypterFactory,
	sourceFactory common.EncrypterFactory,
	destFactory common.EncrypterFactory,
	logger adapters.Logger,
	auditLog auditlog.AuditLogger,
) (*Syncer, error) {
	return NewSyncerWithProvider(context.Background(), nil, policy, backendFactory, sourceFactory, destFactory, logger, auditLog)
}

// NewSyncerWithProvider creates a Syncer whose backends are configured with the
// handles a CredentialProvider yields for each target. The handles are
// destroyed as soon as their backend is configured. A nil provider selects the
// SDK default credential chain, as NewSyncer does. The encrypter factories are
// checked as NewSyncer checks them, before the provider is asked for a handle.
func NewSyncerWithProvider(
	ctx context.Context,
	provider CredentialProvider,
	policy common.ReplicationPolicy,
	backendFactory common.EncrypterFactory,
	sourceFactory common.EncrypterFactory,
	destFactory common.EncrypterFactory,
	logger adapters.Logger,
	auditLog auditlog.AuditLogger,
) (*Syncer, error) {
	backendFactory, sourceFactory, destFactory, err := syncFactories(&policy,
		policyFactories{backend: backendFactory, source: sourceFactory, dest: destFactory})
	if err != nil {
		return nil, err
	}

	// Create source and destination backends
	source, err := newBackend(ctx, provider, CredentialTarget{PolicyID: policy.ID, Side: SourceSide},
		policy.SourceBackend, policy.SourceSettings)
	if err != nil {
		return nil, err
	}

	dest, err := newBackend(ctx, provider, CredentialTarget{PolicyID: policy.ID, Side: DestinationSide},
		policy.DestinationBackend, policy.DestinationSettings)
	if err != nil {
		return nil, err
	}

	// Before a wrapper hides the backend
	openSource, err := sourceRoot(source, policy)
	if err != nil {
		return nil, err
	}

	// Set backend at-rest encryption if applicable (Layer 1)
	var removed []string
	if policy.Encryption != nil && policy.Encryption.Backend != nil && policy.Encryption.Backend.Enabled {
		if policy.SourceBackend == backendLocal {
			if err := setAtRestFactory(source, backendFactory, policy.ID, SourceSide); err != nil {
				return nil, err
			}
			removed = append(removed, "at_rest_encryption_algorithm", "at_rest_encryption_key_id")
		}
		if policy.DestinationBackend == backendLocal {
			if err := setAtRestFactory(dest, backendFactory, policy.ID, DestinationSide); err != nil {
				return nil, err
			}
		}
	}

	// Apply CLIENT-SIDE DEK encryption based on mode (Layers 2 & 3)
	switch policy.ReplicationMode {
	case common.ReplicationModeTransparent:
		// In transparent mode, decrypt at source and re-encrypt at destination
		if policy.Encryption != nil && policy.Encryption.Source != nil && policy.Encryption.Source.Enabled {
			source = common.NewEncryptedStorage(source, sourceFactory)
			removed = append(removed, "encryption_algorithm", "encryption_key_id")
		}
		if policy.Encryption != nil && policy.Encryption.Destination != nil && policy.Encryption.Destination.Enabled {
			dest = common.NewEncryptedStorage(dest, destFactory)
		}

	case common.ReplicationModeOpaque:
		// In opaque mode, don't wrap with DEK encryption - copy blobs as-is
		// Backend at-rest encryption still applies if configured

	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedReplicationMode, policy.ReplicationMode)
	}

	return &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   logger,
		auditLog: auditLog,
		metrics:  NewReplicationMetrics(),

		openSource:     openSource,
		removedEntries: removed,
	}, nil
}

// rootOpener is a backend that holds its directory open. The directory keeps its place in
// the store when its path is renamed or the working directory changes.
type rootOpener interface {
	OpenRoot() (*os.Root, error)
}

// sourceRoot returns what opens the directory of the local source of the policy, or nil
// when the source has none. factory.RegisterStorage can put a store of another type in
// place of the local backend. When that one does not open its directory itself, its path
// or the settings name it.
func sourceRoot(source common.Storage, policy common.ReplicationPolicy) (func() (*os.Root, error), error) {
	if policy.SourceBackend != backendLocal {
		return nil, nil
	}
	if store, ok := source.(rootOpener); ok {
		return store.OpenRoot, nil
	}
	dir := policy.SourceSettings["path"]
	if store, ok := source.(common.PathAccessor); ok {
		dir = store.LocalPath()
	}
	if dir == "" {
		return nil, nil
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to find the directory of the source: %w", err)
	}
	return func() (*os.Root, error) { return os.OpenRoot(dir) }, nil
}

// atRestEncrypted is a backend that encrypts its objects at rest. factory.RegisterStorage
// can put a store of another type, such as one that holds a *local.Local, in place of the
// local backend.
type atRestEncrypted interface {
	SetAtRestEncrypterFactory(factory common.EncrypterFactory)
}

// setAtRestFactory gives the backend the at-rest factory that the policy needs. A backend
// that does not take one would store plaintext, so it is refused.
func setAtRestFactory(backend common.Storage, encrypters common.EncrypterFactory, policyID string, side TargetSide) error {
	encrypted, ok := backend.(atRestEncrypted)
	if !ok {
		return fmt.Errorf("%w: policy %s enables backend encryption, but its %s backend does not support it",
			common.ErrInvalidArgument, policyID, side)
	}
	encrypted.SetAtRestEncrypterFactory(encrypters)
	return nil
}

// newBackend configures one target's backend. The provider's handles live only
// for the Configure call: they are destroyed whether or not it succeeds.
func newBackend(
	ctx context.Context,
	provider CredentialProvider,
	target CredentialTarget,
	backendType string,
	settings map[string]string,
) (common.Storage, error) {
	var creds common.Credentials
	if provider != nil {
		var err error
		creds, err = provider.Credentials(ctx, target)
		if err != nil {
			_ = destroyCredentials(creds)
			return nil, &CredentialProviderError{Target: target, Err: err}
		}
	}

	storage, err := factory.NewStorage(backendType, settings, creds)
	if destroyErr := destroyCredentials(creds); destroyErr != nil && err == nil {
		err = destroyErr
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create %s backend: %w", target.Side, err)
	}
	return storage, nil
}

// SyncAll synchronizes all changed objects from source to destination.
func (s *Syncer) SyncAll(ctx context.Context) (*common.SyncResult, error) {
	startTime := time.Now()
	result := &common.SyncResult{
		PolicyID: s.policy.ID,
	}

	// Detect changes
	detector := NewChangeDetector(s.source, s.dest)
	changedKeys, err := detector.DetectChanges(ctx, s.policy.SourcePrefix)
	if err != nil {
		return nil, fmt.Errorf("change detection failed: %w", err)
	}

	// Sync each changed object
	for _, key := range changedKeys {
		size, err := s.SyncObject(ctx, key)
		if err != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", key, err))
			s.logger.Error(ctx, "Object sync failed",
				adapters.Field{Key: fieldKey, Value: key},
				adapters.Field{Key: fieldError, Value: err.Error()})
		} else {
			result.Synced++
			result.BytesTotal += size
		}
	}

	result.Duration = time.Since(startTime)

	// Update metrics
	s.metrics.IncrementObjectsSynced(int64(result.Synced))
	s.metrics.IncrementErrors(int64(result.Failed))
	s.metrics.IncrementBytesSynced(result.BytesTotal)
	s.metrics.RecordSync(result.Duration)

	s.logger.Info(ctx, "Sync completed",
		adapters.Field{Key: fieldPolicyID, Value: s.policy.ID},
		adapters.Field{Key: "synced", Value: result.Synced},
		adapters.Field{Key: fieldFailed, Value: result.Failed},
		adapters.Field{Key: "duration", Value: result.Duration.String()})

	return result, nil
}

// SyncAllParallel synchronizes all changed objects using a worker pool.
// This provides better performance for large datasets through parallel processing.
func (s *Syncer) SyncAllParallel(ctx context.Context, workerCount int) (*common.SyncResult, error) {
	startTime := time.Now()
	result := &common.SyncResult{
		PolicyID: s.policy.ID,
	}

	if workerCount <= 0 {
		workerCount = 4 // Default to 4 workers
	}

	// Detect changes
	detector := NewChangeDetector(s.source, s.dest)
	changedKeys, err := detector.DetectChanges(ctx, s.policy.SourcePrefix)
	if err != nil {
		return nil, fmt.Errorf("change detection failed: %w", err)
	}

	if len(changedKeys) == 0 {
		result.Duration = time.Since(startTime)
		s.logger.Info(ctx, "No changes detected",
			adapters.Field{Key: fieldPolicyID, Value: s.policy.ID})
		return result, nil
	}

	s.logger.Info(ctx, "Starting parallel sync",
		adapters.Field{Key: fieldPolicyID, Value: s.policy.ID},
		adapters.Field{Key: "objects", Value: len(changedKeys)},
		adapters.Field{Key: "workers", Value: workerCount})

	// Create worker pool
	pool := NewWorkerPool(WorkerPoolConfig{
		WorkerCount: workerCount,
		QueueSize:   len(changedKeys),
		Logger:      s.logger,
	})

	// Start workers with sync processor
	pool.Start(func(ctx context.Context, item WorkItem) WorkResult {
		size, err := s.SyncObject(ctx, item.Key)
		return WorkResult{
			Key:       item.Key,
			Size:      size,
			Err:       err,
			Succeeded: err == nil,
		}
	})

	// Submit all work items
	for _, key := range changedKeys {
		if err := pool.Submit(WorkItem{Key: key}); err != nil {
			s.logger.Error(ctx, "Failed to submit work item",
				adapters.Field{Key: fieldKey, Value: key},
				adapters.Field{Key: fieldError, Value: err.Error()})
			result.Failed++
		}
	}

	// Collect results
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()
		for workResult := range pool.Results() {
			mu.Lock()
			if workResult.Succeeded {
				result.Synced++
				result.BytesTotal += workResult.Size
			} else {
				result.Failed++
				result.Errors = append(result.Errors,
					fmt.Sprintf("%s: %v", workResult.Key, workResult.Err))
			}
			mu.Unlock()
		}
	}()

	// Shutdown pool and wait for results
	pool.Shutdown()
	wg.Wait()

	result.Duration = time.Since(startTime)

	// Update metrics
	s.metrics.IncrementObjectsSynced(int64(result.Synced))
	s.metrics.IncrementErrors(int64(result.Failed))
	s.metrics.IncrementBytesSynced(result.BytesTotal)
	s.metrics.RecordSync(result.Duration)

	s.logger.Info(ctx, "Parallel sync completed",
		adapters.Field{Key: fieldPolicyID, Value: s.policy.ID},
		adapters.Field{Key: "synced", Value: result.Synced},
		adapters.Field{Key: fieldFailed, Value: result.Failed},
		adapters.Field{Key: "bytes", Value: result.BytesTotal},
		adapters.Field{Key: "duration", Value: result.Duration.String()})

	return result, nil
}

// SyncObject synchronizes a single object from source to destination.
// Returns the size of the object synced.
func (s *Syncer) SyncObject(ctx context.Context, key string) (int64, error) {
	// Get from source (automatically decrypted if encrypted)
	reader, err := s.source.GetWithContext(ctx, key)
	if err != nil {
		return 0, fmt.Errorf("failed to read source: %w", err)
	}
	defer func() { _ = reader.Close() }()

	// Get source metadata
	srcMetadata, err := s.source.GetMetadata(ctx, key)
	if err != nil {
		return 0, fmt.Errorf("failed to get metadata: %w", err)
	}
	// Guard: backends may return nil on best-effort stub implementations.
	if srcMetadata == nil {
		srcMetadata = &common.Metadata{}
	}

	if len(s.removedEntries) > 0 {
		srcMetadata = decodedMetadata(srcMetadata, s.removedEntries)
	}

	// Put to destination (automatically encrypted if enabled)
	err = s.dest.PutWithMetadata(ctx, key, reader, srcMetadata)
	if err != nil {
		_ = s.auditLog.LogObjectMutation(ctx, "replication_failed",
			"", "", "", key, "", "", 0, "failure", err)
		return 0, fmt.Errorf("failed to write destination: %w", err)
	}

	// Audit log success
	_ = s.auditLog.LogObjectMutation(ctx, "replication_success",
		"", "", "", key, "", "", srcMetadata.Size, "success", nil)

	s.logger.Debug(ctx, "Object synced",
		adapters.Field{Key: fieldKey, Value: key},
		adapters.Field{Key: "size", Value: srcMetadata.Size})

	return srcMetadata.Size, nil
}

// decodedMetadata returns a copy of the metadata of an encrypted object without the entries
// of the encryption layers that the source has taken off its content. A destination that
// encrypts records its own, and any other one must not name a key that the content does not
// need. The entries of a layer that is still on the content stay.
func decodedMetadata(metadata *common.Metadata, removed []string) *common.Metadata {
	decoded := *metadata
	decoded.Custom = maps.Clone(metadata.Custom)
	maps.DeleteFunc(decoded.Custom, func(entry, _ string) bool {
		return slices.ContainsFunc(removed, func(name string) bool { return strings.EqualFold(entry, name) })
	})
	return &decoded
}

// GetMetrics returns the current replication metrics.
func (s *Syncer) GetMetrics() *ReplicationMetrics {
	return s.metrics
}

// Close releases any resources held by the syncer.
// This is a no-op for now but provides a cleanup hook for future enhancements.
func (s *Syncer) Close() error {
	return nil
}

// SyncIncremental synchronizes only unprocessed changes from the change log.
// This provides efficient incremental replication by processing only new changes
// since the last sync, rather than scanning all objects.
// A change that was applied but could not be marked as processed counts as synced
// or deleted, and the errors of the result name it. The next sync applies it again
// if it is still in the change log. If the log was rotated in the meantime, the
// change is in a backup, where no sync looks for it, and is not applied again. Nor is
// it when the change was marked and only the sync of the directory failed after that.
// The next sync starts only when the mark is durable.
// A delete of an object that the destination does not have counts as applied.
// Only the changes under the source prefix of the policy are applied. Any other one
// is marked as processed by the policy, so that it does not hold up the rotation of
// the change log, and no counter of the result includes it. A source prefix that the
// local backend refuses to list fails the sync, as it fails SyncAll, and every change
// stays pending.
// Syncs of one policy on the same JSONLChangeLog file take turns, also those of other
// processes, because a change that is applied after a later one would undo it. A sync
// waits for its turn until the context ends. Writers do not wait for a sync. The sync
// shares a second lock with them while it reads the log and while it marks a change, and
// these waits end with the context as well. A change that was applied but not marked by
// then stays pending, the errors of the result name it, and the next sync applies it
// again. With any
// other ChangeLog the caller has to run one sync of a policy at a time.
// An object has the name at the destination under which the source lists it, as after
// SyncAll, also when a change spells its key in another way. A change whose key the
// local backend refuses, such as an absolute path, names no object of the source. It
// counts as failed and stays pending, until MarkProcessed is called for its key.
// v0.9.2-alpha and earlier recorded the key of the caller. When such a key goes through a
// link to a directory, a put is about the object that the link leads to now. A delete is
// about another one when the link has moved since, and the log does not say so. So it is
// applied only when the destination has an object under the recorded name and none under
// the name that the link leads to, and the source has no object that a later put of the key
// does not explain. Any other delete through a link counts as failed and stays pending in
// the same way, and so does a change whose link leads out of the store. This also holds
// when the source prefix covers only one of the two names. A delete of a recorded name
// outside the source prefix removes nothing and is marked as processed. No later change
// replaces one whose object is not told: a later change with the same key is applied, and
// stays pending as long as the earlier one does.
func (s *Syncer) SyncIncremental(ctx context.Context, changeLog ChangeLog) (*common.SyncResult, error) {
	startTime := time.Now()
	result := &common.SyncResult{
		PolicyID: s.policy.ID,
	}

	// A prefix that the source refuses covers no change, so nothing is read or
	// acknowledged under it
	if err := s.validateSourcePrefix(ctx); err != nil {
		return nil, fmt.Errorf("change detection failed: %w", err)
	}

	// One sync of the policy at a time, from here to the last acknowledgement
	if jsonl, ok := changeLog.(*JSONLChangeLog); ok {
		unlock, err := lockDelivery(ctx, jsonl.filePath, s.policy.ID, jsonl.singleProcess)
		if err != nil {
			return nil, fmt.Errorf("failed to lock the change log for the policy %q: %w", s.policy.ID, err)
		}
		defer unlock()
	}

	// Get unprocessed changes for this policy
	changes, acknowledge, err := pendingChanges(ctx, changeLog, s.policy.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get unprocessed changes: %w", err)
	}

	s.logger.Info(ctx, "Starting incremental sync",
		adapters.Field{Key: fieldPolicyID, Value: s.policy.ID},
		adapters.Field{Key: "unprocessed_changes", Value: len(changes)})

	// Process each change
	unsettled := newUnsettledChanges()
	for i, change := range changes {
		if err := s.validateRecordedKey(ctx, change.Key); err != nil {
			unsettled.addUnknown(change)
			s.reportFailed(ctx, result, change, "Change has an invalid key", err)
			continue
		}
		name, err := s.listedName(change.Key)
		if err != nil {
			unsettled.addUnknown(change)
			s.reportFailed(ctx, result, change, "The object of a change cannot be told", err)
			continue
		}
		if name != change.Key { // a link can lead to a name that the source refuses
			if err := s.validateRecordedKey(ctx, name); err != nil {
				unsettled.addUnknown(change)
				s.reportFailed(ctx, result, change, "Change leads to an invalid key", err)
				continue
			}
		}
		names := s.possibleNames(change, name)
		if !slices.ContainsFunc(names, s.inScope) {
			s.settleOutside(ctx, result, unsettled, change, acknowledge)
			continue
		}
		about, err := s.objectOf(ctx, change, names, changes[i+1:])
		if err != nil {
			unsettled.addUnknown(change)
			s.reportFailed(ctx, result, change, "The object of a change cannot be told", err)
			continue
		}

		var size int64

		switch change.Operation {
		case operationPut:
			// Sync the object
			size, err = s.SyncObject(ctx, about.name)
			if err != nil {
				unsettled.add(about.name, change)
				result.Failed++
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", change.Key, err))
				s.logger.Error(ctx, "Object sync failed",
					adapters.Field{Key: fieldKey, Value: change.Key},
					adapters.Field{Key: fieldOperation, Value: operationPut},
					adapters.Field{Key: fieldError, Value: err.Error()})
			} else {
				result.Synced++
				result.BytesTotal += size
				s.settleApplied(ctx, result, unsettled, about.name, change, acknowledge)
			}

		case operationDelete:
			// Delete from destination
			if !about.outside {
				err = s.deleteCopy(ctx, about.name)
			}
			if err != nil {
				unsettled.add(about.name, change)
				result.Failed++
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", change.Key, err))
				s.logger.Error(ctx, "Object delete failed",
					adapters.Field{Key: fieldKey, Value: change.Key},
					adapters.Field{Key: fieldOperation, Value: operationDelete},
					adapters.Field{Key: fieldError, Value: err.Error()})
			} else {
				if !about.outside {
					result.Deleted++
				}
				s.settleApplied(ctx, result, unsettled, about.name, change, acknowledge)
			}

		default:
			// Only a change log of another type hands one out. The change stays
			// pending, and a later change of the object replaces it.
			unsettled.add(about.name, change)
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v: %q", change.Key, errOperationUnsupported, change.Operation))
			s.logger.Error(ctx, "Unknown operation in change log",
				adapters.Field{Key: fieldKey, Value: change.Key},
				adapters.Field{Key: fieldOperation, Value: change.Operation})
		}
	}

	result.Duration = time.Since(startTime)

	// Update metrics
	s.metrics.IncrementObjectsSynced(int64(result.Synced))
	s.metrics.IncrementErrors(int64(result.Failed))
	s.metrics.IncrementBytesSynced(result.BytesTotal)
	s.metrics.RecordSync(result.Duration)

	s.logger.Info(ctx, "Incremental sync completed",
		adapters.Field{Key: fieldPolicyID, Value: s.policy.ID},
		adapters.Field{Key: "synced", Value: result.Synced},
		adapters.Field{Key: "deleted", Value: result.Deleted},
		adapters.Field{Key: fieldFailed, Value: result.Failed},
		adapters.Field{Key: "bytes", Value: result.BytesTotal},
		adapters.Field{Key: "duration", Value: result.Duration.String()})

	return result, nil
}

// validateSourcePrefix returns the error with which a local source refuses to list the
// source prefix of the policy. Without this check every change would be outside such a
// prefix and would be acknowledged.
func (s *Syncer) validateSourcePrefix(ctx context.Context) error {
	prefix := s.policy.SourcePrefix
	if s.policy.SourceBackend != backendLocal || prefix == "" {
		return nil
	}
	return s.validateRecordedKey(ctx, prefix) // the store checks a prefix as it checks a key
}

// validateRecordedKey returns an error for a key in the change log that the source cannot
// have stored. listedName cleans the key of a local source, so without this check
// /reports/x would name the object reports/x.
func (s *Syncer) validateRecordedKey(ctx context.Context, key string) error {
	if s.policy.SourceBackend != backendLocal {
		return nil
	}
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	// The store refuses further names, such as the file of its lifecycle policies, with
	// any error that wraps common.ErrInvalidArgument.
	// Exists checks the key and does not walk the store. Another error of it says
	// nothing about the key, unless the context ended before the check.
	_, err := s.source.Exists(ctx, key)
	if errors.Is(err, common.ErrInvalidArgument) || err != nil && ctx.Err() != nil {
		return err
	}
	return nil
}

// errLinkOutside refuses a recorded key whose links lead out of the store.
var errLinkOutside = errors.New("a symbolic link in the key leads out of the store")

// errTooManyLinks refuses a recorded key whose links lead in a circle.
var errTooManyLinks = errors.New("too many symbolic links in the key")

// errLinkedObjectStored is the error for a delete that was recorded through a link while
// the source has the object that the link leads to now.
var errLinkedObjectStored = errors.New("the delete goes through a symbolic link, and the source still has the object that the link leads to")

// errTwoCopies is the error for a delete that was recorded through a link while the
// destination has an object under the recorded name and one under the listed name.
var errTwoCopies = errors.New("the delete goes through a symbolic link, and the destination has an object under the recorded name and one under the listed name")

// errOnlyListedCopy is the error for a delete that was recorded through a link while the
// destination has an object only under the listed name. The link can have led to another
// directory when the object was deleted, so that copy can be the one of another object.
var errOnlyListedCopy = errors.New("the delete goes through a symbolic link that can have moved since, and the destination has an object only under the name that the link leads to now")

// errNoCopy is the error for a delete that was recorded through a link while the
// destination has an object under neither name. The copy can be under the name that the
// link led to when the object was deleted.
var errNoCopy = errors.New("the delete goes through a symbolic link that can have moved since, and the destination has an object neither under the recorded name nor under the name that the link leads to now")

// maxLinks is the number of links that listedName follows in one key.
const maxLinks = 255

// spelledName returns a key in the change log as a clean name with slashes. Only a local
// source cleans a key.
func (s *Syncer) spelledName(key string) string {
	if s.policy.SourceBackend != backendLocal {
		return key
	}
	return strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(key)), "/")
}

// listedName returns the name under which the source lists the object of a key in the
// change log. SyncAll uses that name at the destination. The local backend records the
// name that it lists. The one of v0.9.2-alpha and earlier recorded the key of the caller,
// which can need cleaning or go through a link to a directory. A record does not say
// which of them wrote it, so the links in the store decide. A name that is not in the
// store keeps its spelling.
func (s *Syncer) listedName(key string) (string, error) {
	spelled := s.spelledName(key)
	if s.openSource == nil || !strings.Contains(spelled, "/") {
		return spelled, nil
	}
	root, err := s.openSource()
	if err != nil {
		return "", fmt.Errorf("failed to look for links in the key: %w", err)
	}
	defer func() { _ = root.Close() }()

	listed, links := ".", 0
	pending := strings.Split(spelled, "/")
	for len(pending) > 1 { // the store lists a link to an object under its own name
		base := pending[0]
		pending = pending[1:]
		if base == ".." { // only a link has it, and listed has no links
			if listed == "." {
				return "", errLinkOutside
			}
			listed = path.Dir(listed)
			continue
		}
		listed = path.Join(listed, base)
		target, err := linkTarget(root, listed)
		if err != nil {
			return "", fmt.Errorf("failed to look for links in the key: %w", err)
		}
		if target == "" {
			continue
		}
		if links++; links > maxLinks {
			return "", errTooManyLinks
		}
		if filepath.IsAbs(target) || path.IsAbs(filepath.ToSlash(target)) {
			return "", errLinkOutside
		}
		listed = path.Dir(listed)
		pending = append(strings.Split(filepath.ToSlash(target), "/"), pending...)
	}
	if links == 0 {
		return spelled, nil
	}
	return path.Join(listed, pending[0]), nil
}

// linkTarget returns where a name in the store leads, or an empty string when it is no
// link or is not there.
func linkTarget(root *os.Root, name string) (string, error) {
	info, err := root.Lstat(filepath.FromSlash(name))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return "", nil
	}
	return root.Readlink(filepath.FromSlash(name))
}

// possibleNames returns the names that the object of a change can have at the destination:
// the listed name, and for a delete also the recorded name when it goes through a link.
// The directory can have become a link after the delete was recorded, and the source lists
// no object under such a name.
func (s *Syncer) possibleNames(change pendingEvent, name string) []string {
	names := []string{name}
	if spelled := s.spelledName(change.Key); change.Operation == operationDelete && spelled != name {
		names = append(names, spelled)
	}
	return names
}

// changedObject is the object that a change is about.
type changedObject struct {
	// name is the name of the object at the destination, which the policy covers.
	name string
	// outside tells that the policy does not cover the deleted object. Then name is the
	// other name of the change, and the destination has nothing there.
	outside bool
}

// objectOf returns which object a change is about. The names are those of possibleNames,
// and the policy covers at least one of them.
//
// A delete with two names was recorded through a link, or its directory became a link
// later. Only a copy under the recorded name tells its object: an earlier release copied
// the object under that name, and the source lists nothing there. A copy under the listed
// name tells nothing, because the link can have led to another directory at the time of the
// delete, and without any copy the object can still be at the destination under the name of
// that directory. The source prefix applies only after both names were looked up, so a copy
// that the policy does not cover counts as well. An error means that the log and the stores
// do not tell the object.
func (s *Syncer) objectOf(ctx context.Context, change pendingEvent, names []string, later []pendingEvent) (changedObject, error) {
	if len(names) < 2 {
		return changedObject{name: names[0]}, nil
	}
	listed, recorded := names[0], names[1]
	if err := s.checkLinkedDelete(ctx, change, listed, later); err != nil {
		return changedObject{}, err
	}
	copies, err := s.copiesOf(ctx, names)
	if err != nil {
		return changedObject{}, err
	}
	switch {
	case len(copies) > 1:
		return changedObject{}, errTwoCopies
	case len(copies) == 0:
		if err := s.checkDestination(ctx, listed); err != nil {
			return changedObject{}, err
		}
		return changedObject{}, fmt.Errorf("%w: %q", errNoCopy, listed)
	case copies[0] == listed:
		return changedObject{}, fmt.Errorf("%w: %q", errOnlyListedCopy, listed)
	case s.inScope(recorded):
		return changedObject{name: recorded}, nil
	default:
		return changedObject{name: listed, outside: true}, nil
	}
}

// checkLinkedDelete returns an error for a delete that was recorded through a link while
// the source has the object that the link leads to. The link can lead to another
// directory than at the time of the delete, so the delete may be about another object, and
// the copy under the recorded name may be the only one of the object that is there. A put
// of the same key later in the log copies that object again under the listed name. It does
// not tell which object was deleted.
func (s *Syncer) checkLinkedDelete(ctx context.Context, change pendingEvent, name string, later []pendingEvent) error {
	if slices.ContainsFunc(later, func(other pendingEvent) bool {
		return other.Key == change.Key && other.Operation == operationPut
	}) {
		return nil
	}
	stored, err := s.source.Exists(ctx, name)
	if err != nil {
		return fmt.Errorf("failed to look for the object of a link: %w", err)
	}
	if stored {
		return errLinkedObjectStored
	}
	return nil
}

// copiesOf returns which of the names are at the destination.
func (s *Syncer) copiesOf(ctx context.Context, names []string) ([]string, error) {
	var copies []string
	for _, name := range names {
		stored, err := s.dest.Exists(ctx, name)
		if err != nil && !errors.Is(err, syscall.ENOTDIR) { // a file in place of its directory
			return nil, fmt.Errorf("failed to look for the copies of a deleted object: %w", err)
		}
		if err == nil && stored {
			copies = append(copies, name)
		}
	}
	return copies, nil
}

// checkDestination returns an error when the destination cannot be listed. Exists of some
// backends also answers that an object is not there when its bucket is missing, and the
// error of the listing then tells the reason.
func (s *Syncer) checkDestination(ctx context.Context, name string) error {
	if _, err := s.dest.ListWithOptions(ctx, &common.ListOptions{Prefix: name, MaxResults: 1}); err != nil {
		return fmt.Errorf("failed to list the destination of a deleted object: %w", err)
	}
	return nil
}

// deleteCopy deletes an object at the destination. One that is not there needs no delete:
// an earlier sync can have deleted it without marking the change as processed. A delete
// that the destination made and could not record in its own change log is an error, also
// when the error of that log wraps ErrKeyNotFound.
func (s *Syncer) deleteCopy(ctx context.Context, name string) error {
	err := s.dest.DeleteWithContext(ctx, name)
	if lifecycle.Failed(err) {
		return err
	}
	if err != nil {
		return nil // the object is not there
	}
	// Audit log
	_ = s.auditLog.LogObjectMutation(ctx, "replication_delete",
		"", "", "", name, "", "", 0, "success", nil)
	return nil
}

// reportFailed counts a change that stays pending as failed, and its error names it.
func (s *Syncer) reportFailed(ctx context.Context, result *common.SyncResult, change pendingEvent, message string, err error) {
	result.Failed++
	result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", change.Key, err))
	s.logger.Error(ctx, message,
		adapters.Field{Key: fieldKey, Value: change.Key},
		adapters.Field{Key: fieldOperation, Value: change.Operation},
		adapters.Field{Key: fieldError, Value: err.Error()})
}

// inScope tells whether the policy covers a listed name. It compares the name with the
// source prefix as the listing of the source does, which SyncAll uses.
func (s *Syncer) inScope(name string) bool {
	prefix := s.policy.SourcePrefix
	if s.policy.SourceBackend == backendLocal {
		prefix = filepath.ToSlash(prefix)
	}
	return strings.HasPrefix(name, prefix)
}

// errEarlierChangePending is the error for a change that was handled and stays pending
// because an earlier one of the same object, or with the same key, does.
var errEarlierChangePending = errors.New("an earlier change of the same object is still pending")

// unsettledChanges are the changes of one sync that were read and stay pending.
type unsettledChanges struct {
	// byObject has the changes of each known object, in the order of the log.
	byObject map[string][]pendingEvent
	// byKey has the object that the changes with a recorded key are about.
	byKey map[string]keyObject
}

// keyObject is the object of the unsettled changes with one key.
type keyObject struct {
	name string
	// unknown tells that the object of one of the changes cannot be told, or that they are
	// about different objects.
	unknown bool
}

func newUnsettledChanges() *unsettledChanges {
	return &unsettledChanges{byObject: map[string][]pendingEvent{}, byKey: map[string]keyObject{}}
}

// add keeps a change of a known object whose operation failed or that could not be
// acknowledged.
func (u *unsettledChanges) add(name string, change pendingEvent) {
	u.byObject[name] = append(u.byObject[name], change)
	known, ok := u.byKey[change.Key]
	u.byKey[change.Key] = keyObject{name: name, unknown: ok && (known.unknown || known.name != name)}
}

// addUnknown keeps a change whose object cannot be told. No later change replaces it.
func (u *unsettledChanges) addUnknown(change pendingEvent) {
	u.byKey[change.Key] = keyObject{unknown: true}
}

// replaceable tells whether a change of the object name replaces every unsettled change
// with the key. An acknowledgement goes by the key, so without this check it would also
// mark a change of another object, or one whose object cannot be told.
func (u *unsettledChanges) replaceable(key, name string) bool {
	known, ok := u.byKey[key]
	return !ok || !known.unknown && known.name == name
}

// settleApplied acknowledges a change of the object name that was applied, after the
// earlier changes of the same object that are not acknowledged yet. An acknowledgement
// goes by the key, so it leaves out an earlier change with another spelling of it, and a
// delete that ran again later would remove the object that a newer put has copied. While
// an earlier change of the object or with the same key stays pending, so does the new one:
// the next sync then applies all of them in their order.
func (s *Syncer) settleApplied(ctx context.Context, result *common.SyncResult, unsettled *unsettledChanges, name string, change pendingEvent, acknowledge func(pendingEvent) error) {
	wait := func(pendingEvent) error { return errEarlierChangePending }
	if !unsettled.replaceable(change.Key, name) {
		_ = s.settle(ctx, result, change, "applied", wait)
		unsettled.add(name, change)
		return
	}
	earlier := unsettled.byObject[name]
	for i, event := range earlier {
		if event.Key == change.Key {
			continue // acknowledged together with the change
		}
		replace := acknowledge
		if !unsettled.replaceable(event.Key, name) {
			replace = wait
		}
		if !s.settle(ctx, result, event, "replaced by a later change", replace) {
			_ = s.settle(ctx, result, change, "applied", wait)
			unsettled.byObject[name] = earlier[i:]
			unsettled.add(name, change)
			return
		}
	}
	for _, event := range earlier {
		delete(unsettled.byKey, event.Key)
	}
	delete(unsettled.byObject, name)
	if !s.settle(ctx, result, change, "applied", acknowledge) {
		unsettled.add(name, change)
	}
}

// settleOutside acknowledges a change that the policy does not cover. It stays pending
// while an earlier change with the same key does, which is about another object.
func (s *Syncer) settleOutside(ctx context.Context, result *common.SyncResult, unsettled *unsettledChanges, change pendingEvent, acknowledge func(pendingEvent) error) {
	if _, ok := unsettled.byKey[change.Key]; ok {
		acknowledge = func(pendingEvent) error { return errEarlierChangePending }
	}
	_ = s.settle(ctx, result, change, "outside the source prefix", acknowledge)
}

// settle acknowledges a change that was applied or that the policy does not cover, as
// state says, and tells whether that succeeded. When it fails, a change that is still in
// the log stays pending, and the next sync handles it again. One that was rotated away
// with the log is not applied again. An operation that was applied has succeeded, so the
// result keeps counting it and only gets the error.
func (s *Syncer) settle(ctx context.Context, result *common.SyncResult, change pendingEvent, state string, acknowledge func(pendingEvent) error) bool {
	err := acknowledge(change)
	if err == nil {
		return true
	}
	result.Errors = append(result.Errors, fmt.Sprintf("%s: %s but not marked as processed: %v", change.Key, state, err))
	s.logger.Warn(ctx, "Failed to mark change as processed",
		adapters.Field{Key: fieldKey, Value: change.Key},
		adapters.Field{Key: fieldError, Value: err.Error()})
	return false
}

// pendingChanges returns the changes that the policy has not processed yet and
// the function that acknowledges one of them. A JSONLChangeLog acknowledges the
// change that was read, and its waits for the log end with the context. Any other change
// log has only the key to go by.
func pendingChanges(ctx context.Context, changeLog ChangeLog, policyID string) ([]pendingEvent, func(pendingEvent) error, error) {
	if jsonl, ok := changeLog.(*JSONLChangeLog); ok {
		changes, err := jsonl.pending(ctx, policyID)
		return changes, func(change pendingEvent) error { return jsonl.acknowledge(ctx, change, policyID) }, err
	}

	events, err := changeLog.GetUnprocessed(policyID)
	changes := make([]pendingEvent, len(events))
	for i, event := range events {
		changes[i].ChangeEvent = event
	}
	return changes, func(change pendingEvent) error { return changeLog.MarkProcessed(change.Key, policyID) }, err
}
