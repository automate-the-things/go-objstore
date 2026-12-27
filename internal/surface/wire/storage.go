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

package wire

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

const (
	// Destination is the backend type the requests name as an archive
	// destination. NewStorage registers it.
	Destination = "wire-destination"
	// Missing is the key and the policy ID the storage does not have.
	Missing = "missing"

	object    = "reports/2026.txt"
	content   = "annual report"
	policyID  = "expire-reports"
	replicaID = "copy-reports"
	lastPage  = "page-3"

	// argKey names the object key among the recorded arguments.
	argKey = "key"
)

var modified = time.Date(2020, time.January, 2, 3, 4, 5, 0, time.UTC)

// call is one call of the server to its storage.
type call struct {
	name      string
	arguments map[string]any
}

// Storage answers every operation with fixed values and records what it was
// asked, so that a test sees which request fields the server reads.
type Storage struct {
	mu    sync.Mutex
	calls []call
}

var _ common.ReplicationCapable = (*Storage)(nil)

// NewStorage returns an empty recorder and registers Destination.
func NewStorage() *Storage {
	s := &Storage{}
	factory.RegisterArchiver(Destination, func(settings map[string]string, _ common.Credentials) (common.Archiver, error) {
		s.record("configure", map[string]any{"settings": settings})
		return archiver{}, nil
	})
	return s
}

func (s *Storage) record(name string, arguments map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call{name, arguments})
}

// take returns the calls since the last take.
func (s *Storage) take() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

type archiver struct{}

func (archiver) Put(_ string, data io.Reader) error {
	_, err := io.Copy(io.Discard, data)
	return err
}

func metadata() *common.Metadata {
	return &common.Metadata{
		ContentType: "text/plain", ContentEncoding: "identity",
		Size: int64(len(content)), LastModified: modified, ETag: "etag-1",
		Custom: map[string]string{"owner": "finance"},
	}
}

func find(key string) error {
	if key == Missing {
		return common.ErrKeyNotFound
	}
	return nil
}

func findPolicy(id string) error {
	if id == Missing {
		return common.ErrPolicyNotFound
	}
	return nil
}

// Configure implements common.Storage.
func (s *Storage) Configure(map[string]string, common.Credentials) error { return nil }

// Put implements common.Storage.
func (s *Storage) Put(key string, data io.Reader) error {
	return s.PutWithMetadata(context.Background(), key, data, nil)
}

// PutWithContext implements common.Storage.
func (s *Storage) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	return s.PutWithMetadata(ctx, key, data, nil)
}

// PutWithMetadata implements common.Storage.
func (s *Storage) PutWithMetadata(_ context.Context, key string, data io.Reader, meta *common.Metadata) error {
	body, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	s.record("put", map[string]any{argKey: key, "data": string(body), "metadata": written(meta)})
	return nil
}

// written returns the metadata a client can set. The server fills in the rest.
func written(meta *common.Metadata) map[string]any {
	if meta == nil {
		return nil
	}
	return map[string]any{
		"content_type": meta.ContentType, "content_encoding": meta.ContentEncoding, "custom": meta.Custom,
	}
}

// Get implements common.Storage.
func (s *Storage) Get(key string) (io.ReadCloser, error) {
	s.record("get", map[string]any{argKey: key})
	if err := find(key); err != nil {
		return nil, err
	}
	return io.NopCloser(strings.NewReader(content)), nil
}

// GetWithContext implements common.Storage.
func (s *Storage) GetWithContext(_ context.Context, key string) (io.ReadCloser, error) {
	return s.Get(key)
}

// GetMetadata implements common.Storage.
func (s *Storage) GetMetadata(_ context.Context, key string) (*common.Metadata, error) {
	s.record("get_metadata", map[string]any{argKey: key})
	if err := find(key); err != nil {
		return nil, err
	}
	return metadata(), nil
}

// UpdateMetadata implements common.Storage.
func (s *Storage) UpdateMetadata(_ context.Context, key string, meta *common.Metadata) error {
	s.record("update_metadata", map[string]any{argKey: key, "metadata": written(meta)})
	return find(key)
}

// Delete implements common.Storage.
func (s *Storage) Delete(key string) error {
	s.record("delete", map[string]any{argKey: key})
	return find(key)
}

// DeleteWithContext implements common.Storage.
func (s *Storage) DeleteWithContext(_ context.Context, key string) error { return s.Delete(key) }

// Exists implements common.Storage.
func (s *Storage) Exists(_ context.Context, key string) (bool, error) {
	s.record("exists", map[string]any{argKey: key})
	return key != Missing, nil
}

// List implements common.Storage.
func (s *Storage) List(prefix string) ([]string, error) {
	s.record("list", map[string]any{"prefix": prefix})
	return []string{object}, nil
}

// ListWithContext implements common.Storage.
func (s *Storage) ListWithContext(_ context.Context, prefix string) ([]string, error) {
	return s.List(prefix)
}

// ListWithOptions implements common.Storage. Every page but the last names the
// next one.
func (s *Storage) ListWithOptions(_ context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	s.record("list", map[string]any{
		"prefix": opts.Prefix, "delimiter": opts.Delimiter,
		"max_results": opts.MaxResults, "continue_from": opts.ContinueFrom,
	})
	if opts.ContinueFrom == lastPage {
		return &common.ListResult{}, nil
	}
	return &common.ListResult{
		Objects:        []*common.ObjectInfo{{Key: object, Metadata: metadata()}},
		CommonPrefixes: []string{"reports/old/"},
		NextToken:      lastPage,
		Truncated:      true,
	}, nil
}

// Archive implements common.Storage.
func (s *Storage) Archive(key string, _ common.Archiver) error {
	s.record("archive", map[string]any{argKey: key})
	return find(key)
}

// AddPolicy implements common.LifecycleManager.
func (s *Storage) AddPolicy(policy common.LifecyclePolicy) error {
	s.record("add_policy", map[string]any{
		"id": policy.ID, "prefix": policy.Prefix, "action": policy.Action,
		"retention": policy.Retention.String(), "destination": policy.Destination != nil,
	})
	return nil
}

// RemovePolicy implements common.LifecycleManager.
func (s *Storage) RemovePolicy(id string) error {
	s.record("remove_policy", map[string]any{"id": id})
	return findPolicy(id)
}

// GetPolicies implements common.LifecycleManager.
func (s *Storage) GetPolicies() ([]common.LifecyclePolicy, error) {
	s.record("get_policies", nil)
	return []common.LifecyclePolicy{
		{ID: policyID, Prefix: "reports/", Retention: 30 * 24 * time.Hour, Action: "delete"},
	}, nil
}

// GetReplicationManager implements common.ReplicationCapable.
func (s *Storage) GetReplicationManager() (common.ReplicationManager, error) {
	return replicator{storage: s}, nil
}

// replicator is the replication side of a Storage. The server calls none of
// the methods of the embedded nil interface.
type replicator struct {
	common.ReplicationManager

	storage *Storage
}

func replica(id string) common.ReplicationPolicy {
	return common.ReplicationPolicy{
		ID: id, SourceBackend: "local", SourceSettings: map[string]string{"path": "/srv/source"},
		SourcePrefix: "reports/", DestinationBackend: "s3",
		DestinationSettings: map[string]string{"bucket": "copies"},
		CheckInterval:       5 * time.Minute, LastSyncTime: modified, Enabled: true,
		ReplicationMode: common.ReplicationModeTransparent,
		Encryption: &common.EncryptionPolicy{
			Backend:     &common.EncryptionConfig{Enabled: true, Provider: "noop", DefaultKey: "backend-id"},
			Source:      &common.EncryptionConfig{Enabled: true, Provider: "noop", DefaultKey: "source-id"},
			Destination: &common.EncryptionConfig{Enabled: true, Provider: "noop", DefaultKey: "destination-id"},
		},
	}
}

func (r replicator) AddPolicy(policy common.ReplicationPolicy) error {
	r.storage.record("add_replication_policy", map[string]any{
		"id": policy.ID, "source_backend": policy.SourceBackend, "source_settings": policy.SourceSettings,
		"source_prefix": policy.SourcePrefix, "destination_backend": policy.DestinationBackend,
		"destination_settings": policy.DestinationSettings, "check_interval": policy.CheckInterval.String(),
		"enabled": policy.Enabled, "replication_mode": policy.ReplicationMode, "encryption": policy.Encryption,
	})
	return nil
}

func (r replicator) RemovePolicy(id string) error {
	r.storage.record("remove_replication_policy", map[string]any{"id": id})
	return findPolicy(id)
}

func (r replicator) GetPolicy(id string) (*common.ReplicationPolicy, error) {
	r.storage.record("get_replication_policy", map[string]any{"id": id})
	if err := findPolicy(id); err != nil {
		return nil, err
	}
	return new(replica(id)), nil
}

func (r replicator) GetPolicies() ([]common.ReplicationPolicy, error) {
	r.storage.record("get_replication_policies", nil)
	return []common.ReplicationPolicy{replica(replicaID)}, nil
}

func (r replicator) sync(id string, workers int) (*common.SyncResult, error) {
	r.storage.record("sync", map[string]any{"id": id, "workers": workers})
	if err := findPolicy(id); err != nil {
		return nil, err
	}
	return &common.SyncResult{
		PolicyID: id, Synced: 3, Deleted: 2, Failed: 1, BytesTotal: 2048,
		Duration: 1500 * time.Millisecond, Errors: []string{"reports/2025.txt: access denied"},
	}, nil
}

func (r replicator) SyncAll(context.Context) (*common.SyncResult, error) { return r.sync("", 0) }

func (r replicator) SyncPolicy(_ context.Context, id string) (*common.SyncResult, error) {
	return r.sync(id, 0)
}

func (r replicator) SyncAllParallel(_ context.Context, workers int) (*common.SyncResult, error) {
	return r.sync("", workers)
}

func (r replicator) SyncPolicyParallel(_ context.Context, id string, workers int) (*common.SyncResult, error) {
	return r.sync(id, workers)
}

// GetReplicationStatus is the method the servers look for beside the interface.
func (r replicator) GetReplicationStatus(id string) (*replication.ReplicationStatus, error) {
	r.storage.record("get_replication_status", map[string]any{"id": id})
	if err := findPolicy(id); err != nil {
		return nil, err
	}
	return &replication.ReplicationStatus{
		PolicyID: id, SourceBackend: "local", DestinationBackend: "s3", Enabled: true,
		TotalObjectsSynced: 3, TotalObjectsDeleted: 2, TotalBytesSynced: 2048, TotalErrors: 1,
		LastSyncTime: modified, AverageSyncDuration: 1500 * time.Millisecond, SyncCount: 4,
	}, nil
}
