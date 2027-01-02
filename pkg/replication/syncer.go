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
	"maps"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/local"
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

const (
	backendLocal    = "local"
	operationPut    = "put"
	operationDelete = "delete"
)

// maxCopies is how often SyncObject copies an object whose source is replaced
// during each copy before it gives up.
const maxCopies = 5

// Syncer handles synchronization of objects between source and destination backends.
type Syncer struct {
	policy   common.ReplicationPolicy
	source   common.Storage
	dest     common.Storage
	logger   adapters.Logger
	auditLog auditlog.AuditLogger
	metrics  *ReplicationMetrics
}

// NewSyncer creates a new Syncer with proper encryption wrapping based on the policy.
// It handles three-layer encryption:
// - Layer 1: Backend at-rest encryption (for local backends)
// - Layer 2: Source DEK (client-side encryption)
// - Layer 3: Destination DEK (client-side encryption)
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
// SDK default credential chain, as NewSyncer does.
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

	// Set backend at-rest encryption if applicable (Layer 1)
	if policy.Encryption != nil && policy.Encryption.Backend != nil && policy.Encryption.Backend.Enabled {
		if policy.SourceBackend == backendLocal {
			if localBackend, ok := source.(*local.Local); ok {
				localBackend.SetAtRestEncrypterFactory(backendFactory)
			}
		}
		if policy.DestinationBackend == backendLocal {
			if localBackend, ok := dest.(*local.Local); ok {
				localBackend.SetAtRestEncrypterFactory(backendFactory)
			}
		}
	}

	// Apply CLIENT-SIDE DEK encryption based on mode (Layers 2 & 3)
	switch policy.ReplicationMode {
	case common.ReplicationModeTransparent:
		// In transparent mode, decrypt at source and re-encrypt at destination
		if policy.Encryption != nil && policy.Encryption.Source != nil && policy.Encryption.Source.Enabled {
			source = common.NewEncryptedStorage(source, sourceFactory)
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
	}, nil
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

	storage, err := factory.NewStorage(backendType, withoutLifecycleWorker(settings), creds)
	if destroyErr := destroyCredentials(creds); destroyErr != nil && err == nil {
		err = destroyErr
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create %s backend: %w", target.Side, err)
	}
	return storage, nil
}

// withoutLifecycleWorker returns a copy of settings that starts no scheduled
// lifecycle pass: a replication backend only copies objects, and nobody would
// stop that worker. The other lifecycle settings stay, so the backend still
// refuses to open beside a policy file at its former place. The policy keeps
// its own map unchanged.
func withoutLifecycleWorker(settings map[string]string) map[string]string {
	settings = maps.Clone(settings)
	delete(settings, "runLifecycle")
	return settings
}

// changeDetector returns the detector for the stores of the policy.
func (s *Syncer) changeDetector() *ChangeDetector {
	detector := NewChangeDetector(s.source, s.dest)
	detector.otherProvider = s.policy.SourceBackend != s.policy.DestinationBackend
	return detector
}

// SyncAll synchronizes all changed objects from source to destination.
func (s *Syncer) SyncAll(ctx context.Context) (*common.SyncResult, error) {
	startTime := time.Now()
	result := &common.SyncResult{
		PolicyID: s.policy.ID,
	}

	// Detect changes
	changedKeys, err := s.changeDetector().DetectChanges(ctx, s.policy.SourcePrefix)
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
	changedKeys, err := s.changeDetector().DetectChanges(ctx, s.policy.SourcePrefix)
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
//
// The copy gets the time of its write, so a source replaced while it was read
// would look older than the copy from then on. SyncObject therefore checks the
// source again after the write, and copies it again when it was replaced.
func (s *Syncer) SyncObject(ctx context.Context, key string) (int64, error) {
	size, err := s.copyUnchanged(ctx, key)
	if err != nil {
		return 0, err
	}

	// Audit log success
	_ = s.auditLog.LogObjectMutation(ctx, "replication_success",
		"", "", "", key, "", "", size, "success", nil)

	s.logger.Debug(ctx, "Object synced",
		adapters.Field{Key: fieldKey, Value: key},
		adapters.Field{Key: "size", Value: size})

	return size, nil
}

// copyUnchanged copies an object until the source is the same before and after
// a copy, at most maxCopies times.
func (s *Syncer) copyUnchanged(ctx context.Context, key string) (int64, error) {
	for range maxCopies {
		read, err := s.copyObject(ctx, key)
		if err != nil {
			return 0, err
		}
		after, err := s.source.GetMetadata(ctx, key)
		if err != nil {
			return 0, fmt.Errorf("failed to check the source after the copy: %w", err)
		}
		if after == nil || read.ETag == after.ETag && read.Size == after.Size && read.LastModified.Equal(after.LastModified) {
			return read.Size, nil
		}
	}
	return 0, fmt.Errorf("%w: the source was replaced during each of %d copies", common.ErrObjectChanged, maxCopies)
}

// copyObject copies an object once. It returns the metadata that the source had
// before its data was read.
func (s *Syncer) copyObject(ctx context.Context, key string) (common.Metadata, error) {
	srcMetadata, metadataErr := s.source.GetMetadata(ctx, key)

	// Get from source (automatically decrypted if encrypted)
	reader, err := s.source.GetWithContext(ctx, key)
	if err != nil {
		return common.Metadata{}, fmt.Errorf("failed to read source: %w", err)
	}
	defer func() { _ = reader.Close() }()

	if metadataErr != nil {
		return common.Metadata{}, fmt.Errorf("failed to get metadata: %w", metadataErr)
	}
	// Guard: backends may return nil on best-effort stub implementations.
	if srcMetadata == nil {
		srcMetadata = &common.Metadata{}
	}
	read := *srcMetadata // the destination may change what it is given

	// Put to destination (automatically encrypted if enabled). The copy keeps
	// the revision read, so a pass that gives up on a source replaced during
	// each copy leaves one that the next pass knows to be out of date.
	err = s.dest.PutWithMetadata(ctx, key, reader, withSourceRevision(srcMetadata))
	if err != nil {
		_ = s.auditLog.LogObjectMutation(ctx, "replication_failed",
			"", "", "", key, "", "", 0, "failure", err)
		return common.Metadata{}, fmt.Errorf("failed to write destination: %w", err)
	}
	return read, nil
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
func (s *Syncer) SyncIncremental(ctx context.Context, changeLog ChangeLog) (*common.SyncResult, error) {
	startTime := time.Now()
	result := &common.SyncResult{
		PolicyID: s.policy.ID,
	}

	// Get unprocessed changes for this policy
	changes, err := changeLog.GetUnprocessed(s.policy.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get unprocessed changes: %w", err)
	}

	s.logger.Info(ctx, "Starting incremental sync",
		adapters.Field{Key: fieldPolicyID, Value: s.policy.ID},
		adapters.Field{Key: "unprocessed_changes", Value: len(changes)})

	// Process each change
	for _, change := range changes {
		var size int64
		var err error

		switch change.Operation {
		case operationPut:
			// Sync the object
			size, err = s.SyncObject(ctx, change.Key)
			if err != nil {
				result.Failed++
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", change.Key, err))
				s.logger.Error(ctx, "Object sync failed",
					adapters.Field{Key: fieldKey, Value: change.Key},
					adapters.Field{Key: "operation", Value: operationPut},
					adapters.Field{Key: fieldError, Value: err.Error()})
			} else {
				result.Synced++
				result.BytesTotal += size
				// Mark as processed
				if markErr := changeLog.MarkProcessed(change.Key, s.policy.ID); markErr != nil {
					s.logger.Warn(ctx, "Failed to mark change as processed",
						adapters.Field{Key: fieldKey, Value: change.Key},
						adapters.Field{Key: fieldError, Value: markErr.Error()})
				}
			}

		case operationDelete:
			// Delete from destination
			err = s.dest.DeleteWithContext(ctx, change.Key)
			if err != nil {
				result.Failed++
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", change.Key, err))
				s.logger.Error(ctx, "Object delete failed",
					adapters.Field{Key: fieldKey, Value: change.Key},
					adapters.Field{Key: "operation", Value: operationDelete},
					adapters.Field{Key: fieldError, Value: err.Error()})
			} else {
				result.Deleted++
				// Audit log
				_ = s.auditLog.LogObjectMutation(ctx, "replication_delete",
					"", "", "", change.Key, "", "", 0, "success", nil)

				// Mark as processed
				if markErr := changeLog.MarkProcessed(change.Key, s.policy.ID); markErr != nil {
					s.logger.Warn(ctx, "Failed to mark change as processed",
						adapters.Field{Key: fieldKey, Value: change.Key},
						adapters.Field{Key: fieldError, Value: markErr.Error()})
				}
			}

		default:
			s.logger.Warn(ctx, "Unknown operation in change log",
				adapters.Field{Key: fieldKey, Value: change.Key},
				adapters.Field{Key: "operation", Value: change.Operation})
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
