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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// Structured log field keys used across the replication package.
const (
	fieldKey       = "key"
	fieldError     = "error"
	fieldPath      = "path"
	fieldOperation = "operation"
	fieldPolicyID  = "policy_id"
	fieldFailed    = "failed"
)

const (
	// providerNoop is the encryption provider that does not encrypt.
	providerNoop = "noop"
	// algorithmNone is the algorithm of an encrypter that does not encrypt.
	algorithmNone = "none"
)

// FileSystem interface for testability (matches lifecycle_persistent.go pattern).
type FileSystem interface {
	OpenFile(name string, flag int, perm os.FileMode) (ReplicationFile, error)
	Remove(name string) error
	Rename(src, dst string) error
}

// ReplicationFile represents a file in the replication storage filesystem.
type ReplicationFile interface {
	io.ReadWriteCloser
	io.Seeker
	Truncate(size int64) error
	Sync() error
}

// OSFileSystem is the default OS filesystem implementation.
type OSFileSystem struct{}

// OpenFile opens a file using os.OpenFile.
func (fs *OSFileSystem) OpenFile(name string, flag int, perm os.FileMode) (ReplicationFile, error) {
	return os.OpenFile(name, flag, perm) // #nosec G304 -- Internal filesystem abstraction, paths controlled by application
}

// Remove removes a file using os.Remove.
func (fs *OSFileSystem) Remove(name string) error {
	return os.Remove(name)
}

// Rename renames (moves) a file using os.Rename.
func (fs *OSFileSystem) Rename(src, dst string) error {
	return os.Rename(src, dst)
}

// PersistentReplicationManager manages replication policies with JSON persistence.
type PersistentReplicationManager struct {
	fs         FileSystem
	policyFile string
	policies   map[string]common.ReplicationPolicy
	mutex      sync.RWMutex
	interval   time.Duration
	logger     adapters.Logger
	auditLog   auditlog.AuditLogger

	// credentials supplies each target's protected credential handle at sync
	// time. It is never persisted; nil selects the SDK default chain.
	credentials CredentialProvider

	// allowClientLocalBackends permits policies whose backend type takes a
	// filesystem path. False (the default) refuses them.
	allowClientLocalBackends bool

	// Encryption factories per policy
	backendFactories map[string]common.EncrypterFactory
	sourceFactories  map[string]common.EncrypterFactory
	destFactories    map[string]common.EncrypterFactory

	// factoryRevision counts the changes of the three maps above, so that
	// AddPolicy can tell whether the factories it checked are still registered.
	factoryRevision uint64

	// Metrics per policy
	metrics map[string]*ReplicationMetrics

	// Background processing control
	stopChan chan struct{}
	stopOnce sync.Once
}

// persistedPolicies is the structure used for JSON serialization.
type persistedPolicies struct {
	Policies map[string]common.ReplicationPolicy `json:"policies"`
}

// NewPersistentReplicationManager creates a new persistent replication manager.
// The manager automatically loads existing policies from the policy file.
// If policyFile is empty, it defaults to ".replication-policies.json".
// WithCredentialProvider makes each sync take its targets' credential handles
// from the application's provider; without it the SDK default chain applies.
func NewPersistentReplicationManager(
	fs FileSystem,
	policyFile string,
	interval time.Duration,
	logger adapters.Logger,
	auditLog auditlog.AuditLogger,
	opts ...ManagerOption,
) (*PersistentReplicationManager, error) {
	if fs == nil {
		fs = &OSFileSystem{}
	}

	if policyFile == "" {
		policyFile = common.ReplicationPolicyFile
	}

	if logger == nil {
		logger = adapters.NewNoOpLogger()
	}

	if auditLog == nil {
		auditLog = auditlog.NewNoOpAuditLogger()
	}

	if interval <= 0 {
		interval = 5 * time.Minute // Default interval
	}

	prm := &PersistentReplicationManager{
		fs:               fs,
		policyFile:       policyFile,
		policies:         make(map[string]common.ReplicationPolicy),
		backendFactories: make(map[string]common.EncrypterFactory),
		sourceFactories:  make(map[string]common.EncrypterFactory),
		destFactories:    make(map[string]common.EncrypterFactory),
		metrics:          make(map[string]*ReplicationMetrics),
		interval:         interval,
		logger:           logger,
		auditLog:         auditLog,
		stopChan:         make(chan struct{}),
	}
	for _, opt := range opts {
		opt(prm)
	}

	// Load existing policies
	if err := prm.load(); err != nil {
		// If the file doesn't exist, that's okay - we'll create it on first save
		if !os.IsNotExist(err) {
			return nil, err
		}
		logger.Info(context.Background(), "No existing policy file found, starting fresh",
			adapters.Field{Key: "policy_file", Value: policyFile})
	}

	return prm, nil
}

// AddPolicy adds a new replication policy and persists it to storage.
func (prm *PersistentReplicationManager) AddPolicy(policy common.ReplicationPolicy) error {
	if policy.ID == "" {
		return common.ErrInvalidPolicy
	}

	// A persisted policy never carries a credential: the manager's credential
	// provider supplies the handle at sync time, or the SDK default chain
	// applies. A credential in its settings would be written to disk and is
	// refused instead.
	if err := common.RejectCredentialSettings(policy.SourceSettings); err != nil {
		return err
	}
	if err := common.RejectCredentialSettings(policy.DestinationSettings); err != nil {
		return err
	}
	if err := prm.checkPolicyBackends(policy); err != nil {
		return err
	}

	if err := prm.lockWithCheckedEncryption(&policy); err != nil {
		return err
	}
	defer prm.mutex.Unlock()

	prm.policies[policy.ID] = policy
	// Initialize metrics for the new policy
	if _, exists := prm.metrics[policy.ID]; !exists {
		prm.metrics[policy.ID] = NewReplicationMetrics()
	}

	if err := prm.save(); err != nil {
		return err
	}

	prm.logger.Info(context.Background(), "Replication policy added",
		adapters.Field{Key: fieldPolicyID, Value: policy.ID})

	return nil
}

// lockWithCheckedEncryption locks prm.mutex once the encryption of policy is
// checked against the factories that are registered at that moment. The check
// calls the factories, which are application code and may use the manager, so
// it runs without the lock and is repeated when a registration changed
// meanwhile. The mutex is not locked when an error is returned.
func (prm *PersistentReplicationManager) lockWithCheckedEncryption(policy *common.ReplicationPolicy) error {
	for {
		factories, revision := prm.getFactories(policy.ID)
		if err := checkPolicyEncryption(policy, factories, false); err != nil {
			return err
		}
		prm.mutex.Lock()
		if prm.factoryRevision == revision {
			return nil
		}
		prm.mutex.Unlock()
	}
}

// RemovePolicy removes a replication policy and persists the change.
func (prm *PersistentReplicationManager) RemovePolicy(id string) error {
	prm.mutex.Lock()
	defer prm.mutex.Unlock()

	if _, exists := prm.policies[id]; !exists {
		return common.ErrPolicyNotFound
	}

	delete(prm.policies, id)
	delete(prm.backendFactories, id)
	delete(prm.sourceFactories, id)
	delete(prm.destFactories, id)
	prm.factoryRevision++
	delete(prm.metrics, id)

	if err := prm.save(); err != nil {
		return err
	}

	prm.logger.Info(context.Background(), "Replication policy removed",
		adapters.Field{Key: fieldPolicyID, Value: id})

	return nil
}

// GetPolicy retrieves a replication policy by ID.
func (prm *PersistentReplicationManager) GetPolicy(id string) (*common.ReplicationPolicy, error) {
	prm.mutex.RLock()
	defer prm.mutex.RUnlock()

	policy, exists := prm.policies[id]
	if !exists {
		return nil, common.ErrPolicyNotFound
	}

	return &policy, nil
}

// GetPolicies retrieves all replication policies.
func (prm *PersistentReplicationManager) GetPolicies() ([]common.ReplicationPolicy, error) {
	prm.mutex.RLock()
	defer prm.mutex.RUnlock()

	policies := make([]common.ReplicationPolicy, 0, len(prm.policies))
	for _, p := range prm.policies {
		policies = append(policies, p)
	}

	return policies, nil
}

// GetReplicationStatus retrieves the status and metrics for a specific policy.
func (prm *PersistentReplicationManager) GetReplicationStatus(id string) (*ReplicationStatus, error) {
	prm.mutex.RLock()
	defer prm.mutex.RUnlock()

	policy, exists := prm.policies[id]
	if !exists {
		return nil, common.ErrPolicyNotFound
	}

	metrics, hasMetrics := prm.metrics[id]
	if !hasMetrics {
		metrics = NewReplicationMetrics()
	}

	snapshot := metrics.GetMetricsSnapshot()

	status := &ReplicationStatus{
		PolicyID:            policy.ID,
		SourceBackend:       policy.SourceBackend,
		DestinationBackend:  policy.DestinationBackend,
		Enabled:             policy.Enabled,
		TotalObjectsSynced:  snapshot.TotalObjectsSynced,
		TotalObjectsDeleted: snapshot.TotalObjectsDeleted,
		TotalBytesSynced:    snapshot.TotalBytesSynced,
		TotalErrors:         snapshot.TotalErrors,
		LastSyncTime:        snapshot.LastSyncTime,
		AverageSyncDuration: snapshot.AverageSyncDuration,
		SyncCount:           snapshot.SyncCount,
	}

	return status, nil
}

// SetBackendEncrypterFactory sets the backend at-rest encrypter factory for a policy.
func (prm *PersistentReplicationManager) SetBackendEncrypterFactory(policyID string, factory common.EncrypterFactory) error {
	prm.mutex.Lock()
	defer prm.mutex.Unlock()

	if _, exists := prm.policies[policyID]; !exists {
		return common.ErrPolicyNotFound
	}

	prm.backendFactories[policyID] = factory
	prm.factoryRevision++

	prm.logger.Debug(context.Background(), "Backend encrypter factory set",
		adapters.Field{Key: fieldPolicyID, Value: policyID})

	return nil
}

// SetSourceEncrypterFactory sets the source DEK encrypter factory for a policy.
func (prm *PersistentReplicationManager) SetSourceEncrypterFactory(policyID string, factory common.EncrypterFactory) error {
	prm.mutex.Lock()
	defer prm.mutex.Unlock()

	if _, exists := prm.policies[policyID]; !exists {
		return common.ErrPolicyNotFound
	}

	prm.sourceFactories[policyID] = factory
	prm.factoryRevision++

	prm.logger.Debug(context.Background(), "Source encrypter factory set",
		adapters.Field{Key: fieldPolicyID, Value: policyID})

	return nil
}

// SetDestinationEncrypterFactory sets the destination DEK encrypter factory for a policy.
func (prm *PersistentReplicationManager) SetDestinationEncrypterFactory(policyID string, factory common.EncrypterFactory) error {
	prm.mutex.Lock()
	defer prm.mutex.Unlock()

	if _, exists := prm.policies[policyID]; !exists {
		return common.ErrPolicyNotFound
	}

	prm.destFactories[policyID] = factory
	prm.factoryRevision++

	prm.logger.Debug(context.Background(), "Destination encrypter factory set",
		adapters.Field{Key: fieldPolicyID, Value: policyID})

	return nil
}

// policyFactories are the encrypter factories of one policy as they were
// registered at one moment. A side without a registration is nil.
type policyFactories struct {
	backend, source, dest common.EncrypterFactory
}

// orNoop returns the factories with a noop factory for each side that has none.
func (f policyFactories) orNoop() (backend, source, dest common.EncrypterFactory) {
	backend, source, dest = f.backend, f.source, f.dest
	if backend == nil {
		backend = NewNoopEncrypterFactory()
	}
	if source == nil {
		source = NewNoopEncrypterFactory()
	}
	if dest == nil {
		dest = NewNoopEncrypterFactory()
	}
	return backend, source, dest
}

// getFactories returns the factories registered for a policy and the revision
// of the registrations they were read at.
func (prm *PersistentReplicationManager) getFactories(policyID string) (policyFactories, uint64) {
	prm.mutex.RLock()
	defer prm.mutex.RUnlock()

	return policyFactories{
		backend: prm.backendFactories[policyID],
		source:  prm.sourceFactories[policyID],
		dest:    prm.destFactories[policyID],
	}, prm.factoryRevision
}

// syncFactories returns the encrypter factories a sync of policy uses, given the
// ones it was started with. Each side whose encryption the policy enables must have
// a factory that yields an encrypter for the key the policy names, or the sync is
// refused: without one the sync would write plaintext under a policy that reports a
// key. The key is chosen before the check, so the key that is checked is the one the
// sync uses. A noop factory stands in only for a side that is not enabled.
func syncFactories(
	policy *common.ReplicationPolicy, factories policyFactories,
) (backend, source, dest common.EncrypterFactory, err error) {
	if policy.Encryption != nil {
		factories.backend = pinEnabled(factories.backend, policy.Encryption.Backend)
		factories.source = pinEnabled(factories.source, policy.Encryption.Source)
		factories.dest = pinEnabled(factories.dest, policy.Encryption.Destination)
	}
	if err := checkPolicyEncryption(policy, factories, true); err != nil {
		return nil, nil, nil, err
	}

	backend, source, dest = factories.orNoop()
	if policy.Encryption != nil {
		backend = requireEncrypter(backend, policy.Encryption.Backend, policy.ID, sideBackend)
		source = requireEncrypter(source, policy.Encryption.Source, policy.ID, string(SourceSide))
		dest = requireEncrypter(dest, policy.Encryption.Destination, policy.ID, string(DestinationSide))
	}
	return backend, source, dest, nil
}

// checkPolicyEncryption refuses a policy that enables encryption which a sync
// would not do. A side without a factory is refused only when needFactory is
// set, because a factory can be registered only after its policy was added. It
// calls the factories, so the caller must not hold the manager's mutex.
func checkPolicyEncryption(policy *common.ReplicationPolicy, factories policyFactories, needFactory bool) error {
	if policy.Encryption == nil {
		return nil
	}

	dekUnused := ""
	if policy.ReplicationMode == common.ReplicationModeOpaque {
		dekUnused = "opaque mode copies objects as they are and does not apply it"
	}
	backendUnused := ""
	if policy.SourceBackend != backendLocal && policy.DestinationBackend != backendLocal {
		backendUnused = "it applies to local backends only and the policy names none"
	}

	for _, layer := range []struct {
		side    string
		config  *common.EncryptionConfig
		factory common.EncrypterFactory
		unused  string
		writes  bool // a sync only reads the source
	}{
		{sideBackend, policy.Encryption.Backend, factories.backend, backendUnused, policy.DestinationBackend == backendLocal},
		{string(SourceSide), policy.Encryption.Source, factories.source, dekUnused, false},
		{string(DestinationSide), policy.Encryption.Destination, factories.dest, dekUnused, true},
	} {
		if layer.config == nil || !layer.config.Enabled {
			continue
		}
		reason, cause := layer.unused, error(nil)
		if reason == "" {
			reason, cause = unusableKey(layer.config, layer.factory, needFactory, layer.writes)
		}
		if reason != "" {
			return &encryptionRefusedError{policyID: policy.ID, side: layer.side, reason: reason, cause: cause}
		}
	}
	return nil
}

// unusableKey tells why factory cannot encrypt as config asks, or returns an
// empty reason when it can. A layer that writes needs a key with a name, because
// the factory could take another key for each object otherwise.
func unusableKey(
	config *common.EncryptionConfig, factory common.EncrypterFactory, needFactory, writes bool,
) (string, error) {
	if config.Provider == providerNoop {
		return "its provider does not encrypt", nil
	}
	if factory == nil {
		if needFactory {
			return "no encrypter factory is registered for it", nil
		}
		return "", nil
	}
	pinned := pinKey(factory, config)
	encrypter, err := pinned.GetEncrypter("")
	if err != nil {
		return reasonKeyUnresolved, err
	}
	if encrypter == nil {
		return reasonKeyUnresolved, nil
	}
	if encrypter.Algorithm() == algorithmNone {
		return "its encrypter does not encrypt", nil
	}
	if writes && pinned.keyID == "" {
		return "neither the policy nor its encrypter factory names a key; name one in default_key", nil
	}
	return "", nil
}

// sideBackend names the at-rest layer in an error, next to SourceSide and DestinationSide.
const sideBackend = "backend"

// reasonKeyUnresolved is the reason for a lookup that yields no encrypter.
const reasonKeyUnresolved = "its key cannot be resolved"

// encryptionRefusedError reports a policy whose enabled encryption would not
// be done, before a sync or for one of its objects. The text leaves out the error of the encrypter factory, which is
// application code and could name key material; errors.Is still finds it.
type encryptionRefusedError struct {
	policyID string
	side     string
	reason   string
	cause    error
}

func (e *encryptionRefusedError) Error() string {
	return fmt.Sprintf("replication policy %q enables %s encryption, but %s", e.policyID, e.side, e.reason)
}

func (e *encryptionRefusedError) Unwrap() []error {
	if e.cause == nil {
		return []error{common.ErrInvalidArgument}
	}
	return []error{common.ErrInvalidArgument, e.cause}
}

// pinnedKeyFactory is a factory whose default key does not change, so that a sync
// encrypts with one key, which is the one the policy reports when it names one.
type pinnedKeyFactory struct {
	common.EncrypterFactory
	keyID string
}

func (f *pinnedKeyFactory) DefaultKeyID() string {
	return f.keyID
}

// GetEncrypter resolves an empty key ID, which asks for the default key, to
// the pinned one, because the wrapped factory would take its default of that moment.
func (f *pinnedKeyFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == "" {
		keyID = f.keyID
	}
	return f.EncrypterFactory.GetEncrypter(keyID)
}

// pinKey returns factory with the key of config as its default key, or with the
// default key it has now when config names none. The key stays empty when the factory
// has no name for its default key either. A pinned factory keeps its key.
func pinKey(factory common.EncrypterFactory, config *common.EncryptionConfig) *pinnedKeyFactory {
	if pinned, ok := factory.(*pinnedKeyFactory); ok {
		return pinned
	}
	keyID := config.DefaultKey
	if keyID == "" {
		keyID = factory.DefaultKeyID()
	}
	if keyID == "" {
		keyID = encrypterKeyID(factory)
	}
	return &pinnedKeyFactory{EncrypterFactory: factory, keyID: keyID}
}

// encrypterKeyID returns the key ID that the default encrypter of factory reports, or an
// empty one when factory does not resolve that ID to the same key.
func encrypterKeyID(factory common.EncrypterFactory) string {
	current, err := factory.GetEncrypter("")
	if err != nil || current == nil || current.KeyID() == "" {
		return ""
	}
	named, err := factory.GetEncrypter(current.KeyID())
	if err != nil || named == nil || named.KeyID() != current.KeyID() || named.Algorithm() != current.Algorithm() {
		return ""
	}
	return current.KeyID()
}

// pinEnabled returns factory with a pinned key when config is enabled. It leaves out a
// side without a factory, which the check of the policy refuses.
func pinEnabled(factory common.EncrypterFactory, config *common.EncryptionConfig) common.EncrypterFactory {
	if factory == nil || config == nil || !config.Enabled {
		return factory
	}
	return pinKey(factory, config)
}

// errKeyLost refuses a write or a read of an enabled layer whose encrypter factory
// yields no encrypter although an earlier check has found one.
var errKeyLost = errors.New("the encrypter factory of an enabled encryption yields no encrypter for its key")

// requiredFactory is the factory of an enabled layer. A backend takes a missing
// encrypter for a layer that is not encrypted, so each lookup is checked and not only
// the one before the sync.
type requiredFactory struct {
	*pinnedKeyFactory // its key is the one for writing
	policyID, side    string
}

// GetEncrypter returns an error instead of no encrypter. The text of an error leaves out
// the one of the wrapped factory, as the check before the sync does, because it reaches
// the result and the logs of the sync. For the default key, which
// is the one for writing, an encrypter that does not encrypt is an error too. An
// object that was written with another key stays readable.
func (f *requiredFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	encrypter, err := f.pinnedKeyFactory.GetEncrypter(keyID)
	if err != nil {
		return nil, &encryptionRefusedError{policyID: f.policyID, side: f.side, reason: reasonKeyUnresolved, cause: err}
	}
	if encrypter == nil {
		return nil, errKeyLost
	}
	if keyID != "" && keyID != f.keyID {
		return encrypter, nil
	}
	if encrypter.Algorithm() == algorithmNone {
		return nil, errKeyLost
	}
	return f.named(encrypter), nil
}

// named returns the encrypter for writing with an ID that the factory resolves. A backend
// records the ID that the encrypter reports, and a reader takes its default key of that
// moment for an object without one. An encrypter can report no ID, or one that the
// factory does not know, although the factory has resolved the name of the key.
func (f *requiredFactory) named(encrypter common.Encrypter) common.Encrypter {
	reported := encrypter.KeyID()
	if f.keyID == "" || reported == f.keyID { // without a name a sync only reads
		return encrypter
	}
	if reported != "" {
		known, err := f.EncrypterFactory.GetEncrypter(reported)
		if err == nil && known != nil && known.KeyID() == reported && known.Algorithm() == encrypter.Algorithm() {
			return encrypter
		}
	}
	return namedEncrypter{Encrypter: encrypter, keyID: f.keyID}
}

// namedEncrypter is an encrypter that reports the name under which its factory has
// resolved it.
type namedEncrypter struct {
	common.Encrypter
	keyID string
}

func (e namedEncrypter) KeyID() string {
	return e.keyID
}

// requireEncrypter returns factory with the key of config as its default key. When
// config is enabled, each lookup of the factory has to yield an encrypter. An error of a
// lookup names the policy and the side.
func requireEncrypter(
	factory common.EncrypterFactory, config *common.EncryptionConfig, policyID, side string,
) common.EncrypterFactory {
	if config == nil || !config.Enabled {
		return factory
	}
	return &requiredFactory{pinnedKeyFactory: pinKey(factory, config), policyID: policyID, side: side}
}

// getOrCreateMetrics returns existing metrics or creates new ones for a policy.
func (prm *PersistentReplicationManager) getOrCreateMetrics(policyID string) *ReplicationMetrics {
	prm.mutex.Lock()
	defer prm.mutex.Unlock()

	if metrics, exists := prm.metrics[policyID]; exists {
		return metrics
	}

	metrics := NewReplicationMetrics()
	prm.metrics[policyID] = metrics
	return metrics
}

// SyncAll synchronizes all enabled policies.
func (prm *PersistentReplicationManager) SyncAll(ctx context.Context) (*common.SyncResult, error) {
	policies, err := prm.GetPolicies()
	if err != nil {
		return nil, err
	}

	totalResult := &common.SyncResult{
		PolicyID: "all",
	}

	for _, policy := range policies {
		if !policy.Enabled {
			prm.logger.Debug(ctx, "Skipping disabled policy",
				adapters.Field{Key: fieldPolicyID, Value: policy.ID})
			continue
		}

		result, err := prm.SyncPolicy(ctx, policy.ID)
		if err != nil {
			prm.logger.Error(ctx, "Policy sync failed",
				adapters.Field{Key: fieldPolicyID, Value: policy.ID},
				adapters.Field{Key: fieldError, Value: err.Error()})
			totalResult.Failed++
			if totalResult.Errors == nil {
				totalResult.Errors = make([]string, 0)
			}
			totalResult.Errors = append(totalResult.Errors, policy.ID+": "+err.Error())
			continue
		}

		totalResult.Synced += result.Synced
		totalResult.Deleted += result.Deleted
		totalResult.Failed += result.Failed
		totalResult.BytesTotal += result.BytesTotal
		if result.Errors != nil {
			if totalResult.Errors == nil {
				totalResult.Errors = make([]string, 0)
			}
			totalResult.Errors = append(totalResult.Errors, result.Errors...)
		}
	}

	return totalResult, nil
}

// SyncPolicy synchronizes a specific policy.
func (prm *PersistentReplicationManager) SyncPolicy(ctx context.Context, policyID string) (*common.SyncResult, error) {
	policy, err := prm.GetPolicy(policyID)
	if err != nil {
		return nil, err
	}

	factories, _ := prm.getFactories(policyID)
	syncer, err := NewSyncerWithProvider(ctx, prm.credentials, *policy, factories.backend, factories.source, factories.dest, prm.logger, prm.auditLog)
	if err != nil {
		return nil, err
	}
	policyMetrics := prm.getOrCreateMetrics(policyID)

	result, err := syncer.SyncAll(ctx)

	// Update policy-level metrics
	if result != nil {
		policyMetrics.IncrementObjectsSynced(int64(result.Synced))
		policyMetrics.IncrementObjectsDeleted(int64(result.Deleted))
		policyMetrics.IncrementBytesSynced(result.BytesTotal)
		policyMetrics.IncrementErrors(int64(result.Failed))
		policyMetrics.RecordSync(result.Duration)
	}

	// Update last sync time on success
	if err == nil {
		prm.mutex.Lock()
		p := prm.policies[policyID]
		p.LastSyncTime = time.Now()
		prm.policies[policyID] = p
		_ = prm.save() // Best effort - don't fail the sync if save fails
		prm.mutex.Unlock()
	}

	return result, err
}

// SyncAllParallel synchronizes all enabled policies, running each policy's
// object sync with the given number of worker goroutines. A workerCount <= 0
// selects a sensible default inside the per-policy parallel syncer.
func (prm *PersistentReplicationManager) SyncAllParallel(ctx context.Context, workerCount int) (*common.SyncResult, error) {
	policies, err := prm.GetPolicies()
	if err != nil {
		return nil, err
	}

	totalResult := &common.SyncResult{
		PolicyID: "all",
	}

	for _, policy := range policies {
		if !policy.Enabled {
			prm.logger.Debug(ctx, "Skipping disabled policy",
				adapters.Field{Key: fieldPolicyID, Value: policy.ID})
			continue
		}

		result, err := prm.SyncPolicyParallel(ctx, policy.ID, workerCount)
		if err != nil {
			prm.logger.Error(ctx, "Policy sync failed",
				adapters.Field{Key: fieldPolicyID, Value: policy.ID},
				adapters.Field{Key: fieldError, Value: err.Error()})
			totalResult.Failed++
			if totalResult.Errors == nil {
				totalResult.Errors = make([]string, 0)
			}
			totalResult.Errors = append(totalResult.Errors, policy.ID+": "+err.Error())
			continue
		}

		totalResult.Synced += result.Synced
		totalResult.Deleted += result.Deleted
		totalResult.Failed += result.Failed
		totalResult.BytesTotal += result.BytesTotal
		if len(result.Errors) > 0 {
			totalResult.Errors = append(totalResult.Errors, result.Errors...)
		}
	}

	return totalResult, nil
}

// SyncPolicyParallel synchronizes a specific policy using parallel workers.
func (prm *PersistentReplicationManager) SyncPolicyParallel(ctx context.Context, policyID string, workerCount int) (*common.SyncResult, error) {
	policy, err := prm.GetPolicy(policyID)
	if err != nil {
		return nil, err
	}

	factories, _ := prm.getFactories(policyID)
	syncer, err := NewSyncerWithProvider(ctx, prm.credentials, *policy, factories.backend, factories.source, factories.dest, prm.logger, prm.auditLog)
	if err != nil {
		return nil, err
	}
	policyMetrics := prm.getOrCreateMetrics(policyID)

	result, err := syncer.SyncAllParallel(ctx, workerCount)

	// Update policy-level metrics
	if result != nil {
		policyMetrics.IncrementObjectsSynced(int64(result.Synced))
		policyMetrics.IncrementObjectsDeleted(int64(result.Deleted))
		policyMetrics.IncrementBytesSynced(result.BytesTotal)
		policyMetrics.IncrementErrors(int64(result.Failed))
		policyMetrics.RecordSync(result.Duration)
	}

	// Update last sync time on success
	if err == nil {
		prm.mutex.Lock()
		p := prm.policies[policyID]
		p.LastSyncTime = time.Now()
		prm.policies[policyID] = p
		_ = prm.save() // Best effort - don't fail the sync if save fails
		prm.mutex.Unlock()
	}

	return result, err
}

// Run starts the background sync ticker (blocking).
// This should be run in a goroutine.
func (prm *PersistentReplicationManager) Run(ctx context.Context) {
	ticker := time.NewTicker(prm.interval)
	defer ticker.Stop()

	prm.logger.Info(ctx, "Replication manager started",
		adapters.Field{Key: "interval", Value: prm.interval.String()})

	for {
		select {
		case <-ticker.C:
			prm.logger.Debug(ctx, "Running scheduled sync")
			result, err := prm.SyncAll(ctx)
			if err != nil {
				prm.logger.Error(ctx, "Scheduled sync failed",
					adapters.Field{Key: fieldError, Value: err.Error()})
			} else {
				prm.logger.Info(ctx, "Scheduled sync completed",
					adapters.Field{Key: "synced", Value: result.Synced},
					adapters.Field{Key: fieldFailed, Value: result.Failed},
					adapters.Field{Key: "bytes", Value: result.BytesTotal})
			}

		case <-ctx.Done():
			prm.logger.Info(ctx, "Replication manager stopping (context done)")
			return

		case <-prm.stopChan:
			prm.logger.Info(ctx, "Replication manager stopped")
			return
		}
	}
}

// Stop stops the background sync process. Safe to call multiple times.
func (prm *PersistentReplicationManager) Stop() {
	prm.stopOnce.Do(func() { close(prm.stopChan) })
}

// save persists the current policies to storage atomically.
// Must be called with mutex locked.
// It writes to a sibling temp file, fsyncs it, then renames it over the policy
// file so a crash between write and rename leaves the previous contents intact.
func (prm *PersistentReplicationManager) save() error {
	data := persistedPolicies{
		Policies: prm.policies,
	}

	jsonData, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}

	tmpName := prm.policyFile + ".tmp"
	tmp, err := prm.fs.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = prm.fs.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(jsonData); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := prm.fs.Rename(tmpName, prm.policyFile); err != nil {
		return err
	}
	committed = true
	return nil
}

// load reads policies from storage.
func (prm *PersistentReplicationManager) load() error {
	file, err := prm.fs.OpenFile(prm.policyFile, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	jsonData, err := io.ReadAll(file)
	if err != nil {
		return err
	}

	var data persistedPolicies
	if err := json.Unmarshal(jsonData, &data); err != nil {
		return err
	}

	// Refuse the whole file if any policy names a filesystem backend the
	// manager does not allow: the error names the policy ID.
	for id, policy := range data.Policies {
		if policy.ID == "" {
			policy.ID = id
		}
		if err := prm.checkPolicyBackends(policy); err != nil {
			return fmt.Errorf("load replication policy file %s: %w", prm.policyFile, err)
		}
	}

	// Load policies into the map
	prm.policies = data.Policies
	if prm.policies == nil {
		prm.policies = make(map[string]common.ReplicationPolicy)
	}

	// Initialize metrics for all loaded policies
	for policyID := range prm.policies {
		if _, exists := prm.metrics[policyID]; !exists {
			prm.metrics[policyID] = NewReplicationMetrics()
		}
	}

	prm.logger.Info(context.Background(), "Loaded replication policies",
		adapters.Field{Key: "count", Value: len(prm.policies)})

	return nil
}
