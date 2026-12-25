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

//nolint:err113 // Configuration and initialization errors are intentionally dynamic
package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
	"github.com/jeremyhahn/go-objstore/pkg/validation"
)

var (
	// ErrNotInitialized is returned when the facade is not initialized
	ErrNotInitialized = errors.New("objstore facade not initialized")

	// ErrNoDefaultBackend is returned when no default backend is set
	ErrNoDefaultBackend = errors.New("no default backend configured")

	// ErrBackendNotFound is returned when a backend is not found
	ErrBackendNotFound = errors.New("backend not found")

	// ErrInitializationFailed wraps the error from the first Initialize call
	// when it failed; later calls return the same error.
	ErrInitializationFailed = errors.New("objstore facade initialization failed")

	// ErrListingStalled is returned by ApplyPolicies when a backend reports
	// a truncated listing page but gives no new continuation token.
	ErrListingStalled = errors.New("listing did not advance")
)

// Facade singleton instance
var (
	facade   *ObjstoreFacade
	initOnce sync.Once
	initErr  error
	initMu   sync.RWMutex
)

// ObjstoreFacade provides a simplified API for object storage operations
// across multiple backends. Applications and services use this instead of managing
// Storage instances directly, preventing leaky abstractions.
type ObjstoreFacade struct {
	backends       map[string]common.Storage // backend name -> Storage
	defaultBackend string                    // default backend to use
	mu             sync.RWMutex
}

// BackendConfig defines configuration for a storage backend
// Used with the simplified initialization API
type BackendConfig struct {
	// Type is the backend type (local, s3, gcs, azure)
	Type string

	// Settings contains backend-specific configuration. It must not carry
	// a credential; the backend rejects one.
	Settings map[string]string

	// Credentials holds the protected-memory credential handles passed to the
	// backend. The facade passes them through and does not retain them. The
	// zero value selects the SDK's default credential chain.
	Credentials common.Credentials
}

// FacadeConfig configures the objstore facade
type FacadeConfig struct {
	// Backends is a map of backend name to Storage (legacy approach)
	// Use this when you need to pass pre-configured Storage instances
	Backends map[string]common.Storage

	// BackendConfigs is a map of backend name to BackendConfig (simplified approach)
	// Use this to let the facade create storage instances via the factory
	// If both Backends and BackendConfigs are set, they are merged (Backends takes precedence)
	BackendConfigs map[string]BackendConfig

	// DefaultBackend is the name of the default backend to use
	// when no backend is specified in the key reference
	DefaultBackend string
}

// Initialize sets up the objstore facade
// This should be called once at application startup
//
// Two initialization patterns are supported:
//
// 1. Simplified (recommended) - let facade create backends via factory:
//
//	objstore.Initialize(&objstore.FacadeConfig{
//	    BackendConfigs: map[string]objstore.BackendConfig{
//	        "default": {Type: "local", Settings: map[string]string{"path": "/data"}},
//	    },
//	    DefaultBackend: "default",
//	})
//
// 2. Legacy - pass pre-configured Storage instances:
//
//	storage, _ := factory.NewStorage("local", settings, common.Credentials{})
//	objstore.Initialize(&objstore.FacadeConfig{
//	    Backends: map[string]common.Storage{"default": storage},
//	    DefaultBackend: "default",
//	})
func Initialize(config *FacadeConfig) error {
	initOnce.Do(func() {
		initErr = initialize(config)
		if initErr != nil {
			initErr = fmt.Errorf("%w: %w", ErrInitializationFailed, initErr)
		}
	})

	return initErr
}

// initialize builds the facade from config. Initialize runs it once and
// retains its error so that every later call reports the first failure.
func initialize(config *FacadeConfig) error {
	if config == nil {
		return errors.New("config cannot be nil")
	}

	// Build backends map from both sources
	backends := make(map[string]common.Storage)

	// First, create backends from BackendConfigs (simplified API)
	for name, cfg := range config.BackendConfigs {
		storage, err := factory.NewStorage(cfg.Type, cfg.Settings, cfg.Credentials)
		if err != nil {
			return fmt.Errorf("failed to create backend %q: %w", name, err)
		}
		backends[name] = storage
	}

	// Then, merge in pre-configured Backends (legacy API takes precedence)
	for name, storage := range config.Backends {
		backends[name] = storage
	}

	if len(backends) == 0 {
		return errors.New("at least one backend must be configured")
	}

	// If no default specified, use first backend
	defaultBackend := config.DefaultBackend
	if defaultBackend == "" {
		for name := range backends {
			defaultBackend = name
			break
		}
	}

	// Verify default backend exists
	if _, ok := backends[defaultBackend]; !ok {
		return fmt.Errorf("default backend %s not found in configured backends", defaultBackend)
	}

	facade = &ObjstoreFacade{
		backends:       backends,
		defaultBackend: defaultBackend,
	}
	return nil
}

// Reset clears the facade (useful for testing)
func Reset() {
	initMu.Lock()
	defer initMu.Unlock()

	if facade != nil {
		facade.mu.Lock()
		facade.backends = nil
		facade.mu.Unlock()
	}

	facade = nil
	initErr = nil
	initOnce = sync.Once{}
}

// IsInitialized returns whether the facade has been initialized
func IsInitialized() bool {
	initMu.RLock()
	defer initMu.RUnlock()
	return facade != nil
}

// Backend returns a specific backend by name
func Backend(name string) (common.Storage, error) {
	// Validate backend name to prevent injection attacks
	if err := validation.ValidateBackendName(name); err != nil {
		return nil, fmt.Errorf("invalid backend name: %w", err)
	}

	if !IsInitialized() {
		return nil, ErrNotInitialized
	}

	facade.mu.RLock()
	defer facade.mu.RUnlock()

	storage, ok := facade.backends[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrBackendNotFound, validation.SanitizeForLog(name))
	}

	return storage, nil
}

// DefaultBackend returns the default backend
func DefaultBackend() (common.Storage, error) {
	if !IsInitialized() {
		return nil, ErrNotInitialized
	}

	facade.mu.RLock()
	defer facade.mu.RUnlock()

	if facade.defaultBackend == "" {
		return nil, ErrNoDefaultBackend
	}

	storage, ok := facade.backends[facade.defaultBackend]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrBackendNotFound, facade.defaultBackend)
	}

	return storage, nil
}

// Backends returns the names of all registered backends
func Backends() []string {
	if !IsInitialized() {
		return nil
	}

	facade.mu.RLock()
	defer facade.mu.RUnlock()

	backends := make([]string, 0, len(facade.backends))
	for name := range facade.backends {
		backends = append(backends, name)
	}

	return backends
}

// parseKeyReference parses a key reference in the format:
// - "backend:key" - use specific backend
// - "key" - use default backend
func parseKeyReference(keyRef string) (backend, key string) {
	// Split on first colon only
	parts := strings.SplitN(keyRef, ":", 2)
	if len(parts) == 2 {
		// Format: "backend:key"
		return parts[0], parts[1]
	}
	// Format: "key" (use default backend)
	return "", keyRef
}

// getStorageForKey determines which storage backend to use for a given key reference
func getStorageForKey(keyRef string) (common.Storage, string, error) {
	if !IsInitialized() {
		return nil, "", ErrNotInitialized
	}

	backend, key := parseKeyReference(keyRef)

	var storage common.Storage
	var err error

	if backend == "" {
		// Use default backend
		storage, err = DefaultBackend()
	} else {
		// Use specified backend
		storage, err = Backend(backend)
	}

	if err != nil {
		return nil, "", err
	}

	return storage, key, nil
}

// Simplified API - applications use these functions directly

// Put stores an object in the default backend
func Put(key string, data io.Reader) error {
	// Validate key to prevent injection attacks
	if err := validation.ValidateKey(key); err != nil {
		return fmt.Errorf("invalid key: %w", err)
	}

	storage, err := DefaultBackend()
	if err != nil {
		return err
	}

	return storage.Put(key, data)
}

// PutWithContext stores an object with context support
func PutWithContext(ctx context.Context, keyRef string, data io.Reader) error {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return fmt.Errorf("invalid key reference: %w", err)
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return err
	}

	return storage.PutWithContext(ctx, key, data)
}

// PutWithMetadata stores an object with metadata
func PutWithMetadata(ctx context.Context, keyRef string, data io.Reader, metadata *common.Metadata) error {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return fmt.Errorf("invalid key reference: %w", err)
	}

	// Validate metadata
	if metadata != nil && metadata.Custom != nil {
		if err := common.ValidateMetadata(metadata.Custom); err != nil {
			return fmt.Errorf("invalid metadata: %w", err)
		}
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return err
	}

	return storage.PutWithMetadata(ctx, key, data, metadata)
}

// Get retrieves an object from the default backend
func Get(key string) (io.ReadCloser, error) {
	// Validate key to prevent injection attacks
	if err := validation.ValidateKey(key); err != nil {
		return nil, fmt.Errorf("invalid key: %w", err)
	}

	storage, err := DefaultBackend()
	if err != nil {
		return nil, err
	}

	return storage.Get(key)
}

// GetWithContext retrieves an object with context support
// Supports format: "backend:key" or just "key" (uses default backend)
func GetWithContext(ctx context.Context, keyRef string) (io.ReadCloser, error) {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return nil, fmt.Errorf("invalid key reference: %w", err)
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return nil, err
	}

	return storage.GetWithContext(ctx, key)
}

// GetMetadata retrieves metadata for an object
func GetMetadata(ctx context.Context, keyRef string) (*common.Metadata, error) {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return nil, fmt.Errorf("invalid key reference: %w", err)
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return nil, err
	}

	return storage.GetMetadata(ctx, key)
}

// UpdateMetadata updates metadata for an object
func UpdateMetadata(ctx context.Context, keyRef string, metadata *common.Metadata) error {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return fmt.Errorf("invalid key reference: %w", err)
	}

	// Validate metadata
	if metadata != nil && metadata.Custom != nil {
		if err := common.ValidateMetadata(metadata.Custom); err != nil {
			return fmt.Errorf("invalid metadata: %w", err)
		}
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return err
	}

	return storage.UpdateMetadata(ctx, key, metadata)
}

// Delete removes an object
func Delete(key string) error {
	// Validate key to prevent injection attacks
	if err := validation.ValidateKey(key); err != nil {
		return fmt.Errorf("invalid key: %w", err)
	}

	storage, err := DefaultBackend()
	if err != nil {
		return err
	}

	return storage.Delete(key)
}

// DeleteWithContext removes an object with context support
func DeleteWithContext(ctx context.Context, keyRef string) error {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return fmt.Errorf("invalid key reference: %w", err)
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return err
	}

	return storage.DeleteWithContext(ctx, key)
}

// Exists checks if an object exists
func Exists(ctx context.Context, keyRef string) (bool, error) {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return false, fmt.Errorf("invalid key reference: %w", err)
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return false, err
	}

	return storage.Exists(ctx, key)
}

// List returns a list of keys with the given prefix
func List(prefix string) ([]string, error) {
	// Validate prefix to prevent injection attacks
	if err := validation.ValidatePrefix(prefix); err != nil {
		return nil, fmt.Errorf("invalid prefix: %w", err)
	}

	storage, err := DefaultBackend()
	if err != nil {
		return nil, err
	}

	return storage.List(prefix)
}

// ListWithContext returns a list of keys with context support
func ListWithContext(ctx context.Context, keyRef string) ([]string, error) {
	// Parse key reference to extract backend and prefix
	backend, prefix := parseKeyReference(keyRef)

	// Validate prefix
	if err := validation.ValidatePrefix(prefix); err != nil {
		return nil, fmt.Errorf("invalid prefix: %w", err)
	}

	var storage common.Storage
	var err error

	if backend == "" {
		storage, err = DefaultBackend()
	} else {
		storage, err = Backend(backend)
	}

	if err != nil {
		return nil, err
	}

	return storage.ListWithContext(ctx, prefix)
}

// ListWithOptions returns a paginated list of objects with full metadata
func ListWithOptions(ctx context.Context, backendName string, opts *common.ListOptions) (*common.ListResult, error) {
	// Validate backend name if provided
	var storage common.Storage
	var err error

	if backendName == "" {
		storage, err = DefaultBackend()
	} else {
		if err := validation.ValidateBackendName(backendName); err != nil {
			return nil, fmt.Errorf("invalid backend name: %w", err)
		}
		storage, err = Backend(backendName)
	}

	if err != nil {
		return nil, err
	}

	// Validate prefix in options
	if opts != nil && opts.Prefix != "" {
		if err := validation.ValidatePrefix(opts.Prefix); err != nil {
			return nil, fmt.Errorf("invalid prefix in options: %w", err)
		}
	}

	return storage.ListWithOptions(ctx, opts)
}

// Archive copies an object to an archiver
func Archive(keyRef string, destination common.Archiver) error {
	// Validate key reference to prevent injection attacks
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return fmt.Errorf("invalid key reference: %w", err)
	}

	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return err
	}

	return storage.Archive(key, destination)
}

// AddPolicy adds a lifecycle policy to a backend
func AddPolicy(backendName string, policy common.LifecyclePolicy) error {
	// Validate backend name if provided
	var storage common.Storage
	var err error

	if backendName == "" {
		storage, err = DefaultBackend()
	} else {
		if err := validation.ValidateBackendName(backendName); err != nil {
			return fmt.Errorf("invalid backend name: %w", err)
		}
		storage, err = Backend(backendName)
	}

	if err != nil {
		return err
	}

	// Validate policy prefix
	if policy.Prefix != "" {
		if err := validation.ValidatePrefix(policy.Prefix); err != nil {
			return fmt.Errorf("invalid policy prefix: %w", err)
		}
	}

	if err := policy.ValidateRetention(); err != nil {
		return err
	}

	return storage.AddPolicy(policy)
}

// RemovePolicy removes a lifecycle policy from a backend
func RemovePolicy(backendName string, policyID string) error {
	// Validate backend name if provided
	var storage common.Storage
	var err error

	if backendName == "" {
		storage, err = DefaultBackend()
	} else {
		if err := validation.ValidateBackendName(backendName); err != nil {
			return fmt.Errorf("invalid backend name: %w", err)
		}
		storage, err = Backend(backendName)
	}

	if err != nil {
		return err
	}

	return storage.RemovePolicy(policyID)
}

// GetPolicies retrieves all lifecycle policies from a backend
func GetPolicies(backendName string) ([]common.LifecyclePolicy, error) {
	// Validate backend name if provided
	var storage common.Storage
	var err error

	if backendName == "" {
		storage, err = DefaultBackend()
	} else {
		if err := validation.ValidateBackendName(backendName); err != nil {
			return nil, fmt.Errorf("invalid backend name: %w", err)
		}
		storage, err = Backend(backendName)
	}

	if err != nil {
		return nil, err
	}

	return storage.GetPolicies()
}

// applyPoliciesPageSize is the page size ApplyPolicies lists with. Tests
// lower it to cover more than one page.
var applyPoliciesPageSize = 1000

// ApplyPoliciesResult reports what ApplyPolicies did.
type ApplyPoliciesResult struct {
	// PoliciesCount is the number of policies the backend holds.
	PoliciesCount int
	// ObjectsProcessed counts the objects deleted or archived.
	ObjectsProcessed int
}

// PolicyActionError reports an object a policy could not act on. ApplyPolicies
// passes each one to its onError callback and carries on.
type PolicyActionError func(key, action string, err error)

// ApplyPolicies applies every lifecycle policy of the backend once. It pages
// through the whole listing (following the continuation token until the
// result says there is no more), and deletes or archives the objects of a page
// that are older than a matching policy's retention before it lists the next
// page, so it holds the matches of one page however large the store is. Only
// the object a continuation token names waits until the next page is read,
// since a backend may look that key up to resume. Every age is judged against
// the time the pass began. A failed action is passed to onError (when non-nil)
// and skipped; listing and policy errors are returned. A stored policy without
// a positive retention is skipped and logged, and so is an object the listing
// gives no modification time for.
//
// A listing that does not advance returns ErrListingStalled with the result so
// far, since the pass has already acted on the earlier pages. The page that
// shows it is not acted on.
//
// A delete policy needs a backend that is a common.ConditionalDeleter, an
// archive policy one that is a common.ConditionalArchiver. On any other backend
// the policy is left out before the listing, and so is an archive policy
// without a destination, which is logged. A policy whose first action answers
// common.ErrNotSupported, such as an archive to a destination that cannot be
// read back, or that loses its destination during the pass, ends there. In all
// these cases the pass applies the other policies and returns its counts
// together with an error that wraps common.ErrNotSupported and names the
// backend and those policies.
//
// An action that answers common.ErrUnavailable stops the whole pass, which
// returns its counts so far and that error: the next object would only wait for
// the same store lock again.
func ApplyPolicies(ctx context.Context, backendName string, onError PolicyActionError) (*ApplyPoliciesResult, error) {
	// The backend is resolved once: every step of the pass uses this value
	// and the key as listed, so a colon in a key never names another backend.
	backend, err := policyBackend(backendName)
	if err != nil {
		return nil, err
	}
	policies, err := backend.GetPolicies()
	if err != nil {
		return nil, err
	}
	result := &ApplyPoliciesResult{PoliciesCount: len(policies)}
	policies, leftOut := applicablePolicies(ctx, backend, common.EnforceablePolicies(ctx, policies))
	if len(policies) == 0 {
		return result, leftOutError(backendName, leftOut)
	}

	pass := &policyPass{
		backend: backend,
		onError: onError,
		result:  result,
		ended:   make(map[string]bool),
		leftOut: leftOut,
	}
	var held []policyAction // of the object the last continuation token names
	now := time.Now()
	opts := &common.ListOptions{MaxResults: applyPoliciesPageSize}
	tokens := make(map[string]bool)
	for {
		page, err := backend.ListWithOptions(ctx, opts)
		if err != nil {
			return nil, err
		}
		// A truncated page that does not advance would loop forever or,
		// if the pass stopped there, leave the rest of the store unseen.
		if page.Truncated && (page.NextToken == "" || tokens[page.NextToken]) {
			return result, fmt.Errorf("%w: listing backend %q reported a truncated page without a new continuation token",
				ErrListingStalled, backendName)
		}
		due := slices.Concat(held, dueActions(ctx, page.Objects, policies, now))
		held = nil
		if page.Truncated {
			// A backend that resumes by looking up the token's key would
			// start again from the first object if that key were gone.
			cut := len(due)
			for cut > 0 && due[cut-1].key == page.NextToken {
				cut--
			}
			due, held = due[:cut], slices.Clone(due[cut:])
		}
		if err := pass.act(ctx, due); err != nil {
			if errors.Is(err, common.ErrUnavailable) {
				return result, err
			}
			return nil, err
		}
		if !page.Truncated {
			return result, leftOutError(backendName, pass.leftOut)
		}
		tokens[page.NextToken] = true
		opts = &common.ListOptions{MaxResults: applyPoliciesPageSize, ContinueFrom: page.NextToken}
	}
}

// policyAction is an object a policy is due to act on. It keeps the revision
// the listing showed, so the action applies only to that revision: an object
// replaced since then is left alone.
type policyAction struct {
	key    string
	policy *common.LifecyclePolicy
	seen   common.Metadata
}

// dueActions returns what policies are due to do to objects at now, in the
// order of the listing.
func dueActions(ctx context.Context, objects []*common.ObjectInfo, policies []common.LifecyclePolicy, now time.Time) []policyAction {
	var due []policyAction
	for _, obj := range objects {
		if obj == nil || obj.Metadata == nil {
			continue
		}
		for i := range policies {
			p := &policies[i]
			if !strings.HasPrefix(obj.Key, p.Prefix) {
				continue
			}
			if obj.Metadata.LastModified.IsZero() {
				slog.WarnContext(ctx, "Object skipped by the lifecycle policies",
					slog.String("key", obj.Key),
					slog.String("reason", "the listing gave no modification time, so its age is unknown"))
				break
			}
			if now.Sub(obj.Metadata.LastModified) <= p.Retention {
				continue
			}
			due = append(due, policyAction{key: obj.Key, policy: p, seen: *obj.Metadata})
		}
	}
	return due
}

// policyPass is what one ApplyPolicies call keeps from page to page.
type policyPass struct {
	backend common.Storage
	onError PolicyActionError
	result  *ApplyPoliciesResult
	ended   map[string]bool // IDs of the policies that act no more
	leftOut []string
}

// act carries out actions. The error it returns stops the pass.
func (p *policyPass) act(ctx context.Context, actions []policyAction) error {
	reader, rereads := p.backend.(currentPolicyReader)
	for i := range actions {
		a := &actions[i]
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.ended[a.policy.ID] {
			continue
		}
		// A policy removed or changed since the pass began stops acting. One
		// still held acts as it is now, with its current destination.
		policy := *a.policy
		if rereads {
			current, held, err := reader.CurrentPolicy(a.policy)
			if err != nil {
				return err
			}
			if !held {
				continue
			}
			policy = current
		}
		var actErr error
		switch policy.Action {
		case "delete":
			actErr = deleteIfUnmodified(ctx, p.backend, a.key, &a.seen)
		case "archive":
			if policy.Destination == nil {
				actErr = errNoArchiveDestination
				break
			}
			actErr = archiveIfUnmodified(ctx, p.backend, a.key, &a.seen, policy.Destination)
		default:
			continue
		}
		// An object replaced or removed since the listing is not acted on
		// and is not a failure.
		if errors.Is(actErr, common.ErrObjectChanged) || errors.Is(actErr, common.ErrKeyNotFound) {
			continue
		}
		if errors.Is(actErr, common.ErrUnavailable) {
			return fmt.Errorf("lifecycle pass stopped at %s of %q: %w", policy.Action, a.key, actErr)
		}
		if errors.Is(actErr, common.ErrNotSupported) {
			warnNotApplied(ctx, a.policy.ID, actErr)
			p.ended[a.policy.ID] = true
			p.leftOut = append(p.leftOut, a.policy.ID)
			continue
		}
		if actErr != nil {
			if p.onError != nil {
				p.onError(a.key, policy.Action, actErr)
			}
			continue
		}
		p.result.ObjectsProcessed++
	}
	return nil
}

// currentPolicyReader is a backend that can look a policy up again without a
// provider call. On any other backend a pass uses the policies it read at its
// start.
type currentPolicyReader interface {
	CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error)
}

// policyBackend returns the named backend, or the default one for no name.
func policyBackend(backendName string) (common.Storage, error) {
	if backendName == "" {
		return DefaultBackend()
	}
	if err := validation.ValidateBackendName(backendName); err != nil {
		return nil, fmt.Errorf("invalid backend name: %w", err)
	}
	return Backend(backendName)
}

// applicablePolicies splits policies into those a manual pass can apply on
// storage and the IDs of those it cannot. An action needs a condition that
// names the revision: common.ConditionalDeleter for a delete and
// common.ConditionalArchiver for an archive. An ETag is no such condition,
// since on some backends it names the content only. An archive policy without a
// destination cannot be applied either, and is logged.
func applicablePolicies(ctx context.Context, storage common.Storage, policies []common.LifecyclePolicy) (applicable []common.LifecyclePolicy, leftOut []string) {
	_, deletes := storage.(common.ConditionalDeleter)
	_, archives := storage.(common.ConditionalArchiver)
	for i := range policies {
		action := policies[i].Action
		if (action == "delete" && !deletes) || (action == "archive" && !archives) {
			leftOut = append(leftOut, policies[i].ID)
			continue
		}
		if action == "archive" && policies[i].Destination == nil {
			warnNotApplied(ctx, policies[i].ID, errNoArchiveDestination)
			leftOut = append(leftOut, policies[i].ID)
			continue
		}
		applicable = append(applicable, policies[i])
	}
	return applicable, leftOut
}

// errNoArchiveDestination is why an archive policy without a destination is not
// applied. A policy file does not keep the destination, so a policy read from
// one has none until it is added again.
var errNoArchiveDestination = fmt.Errorf("%w: the archive policy has no destination", common.ErrNotSupported)

// warnNotApplied logs that a pass does not apply the policy, or ends it.
func warnNotApplied(ctx context.Context, policyID string, reason error) {
	slog.WarnContext(ctx, "Lifecycle policy not applied, its objects stay",
		slog.String("policy_id", policyID),
		slog.String("error", reason.Error()))
}

// leftOutError reports the policies a pass did not apply because the backend, or
// the destination of an archive, lacks the capability they need, or because an
// archive has no destination. It is nil when there are none, and otherwise
// wraps common.ErrNotSupported.
func leftOutError(backendName string, policyIDs []string) error {
	if len(policyIDs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: backend %q cannot delete, or archive with a verified copy, only the revision listed, or an archive has no destination, so these lifecycle policies were not applied: %q",
		common.ErrNotSupported, backendLabel(backendName), policyIDs)
}

// backendLabel returns the name to report for backendName: the default
// backend's own name when it is empty.
func backendLabel(backendName string) string {
	if backendName != "" || !IsInitialized() {
		return backendName
	}
	facade.mu.RLock()
	defer facade.mu.RUnlock()
	return facade.defaultBackend
}

// deleteIfUnmodified deletes key from storage only if it is still the revision
// seen. Only common.ConditionalDeleter checks and deletes in one step. Any
// other backend deletes nothing, since a replacement written between a check
// and a plain delete would be lost; the error wraps common.ErrNotSupported.
func deleteIfUnmodified(ctx context.Context, storage common.Storage, key string, seen *common.Metadata) error {
	if err := common.ValidateKey(key); err != nil {
		return fmt.Errorf("invalid key: %w", err)
	}
	cd, ok := storage.(common.ConditionalDeleter)
	if !ok {
		return fmt.Errorf("%w: not deleted, the backend has no conditional delete", common.ErrNotSupported)
	}
	return cd.DeleteIfUnmodified(ctx, key, seen.LastModified)
}

// archiveIfUnmodified archives key from storage to destination only if it is
// still the revision seen. Only common.ConditionalArchiver does that. Any other
// backend archives nothing, and the error wraps common.ErrNotSupported.
func archiveIfUnmodified(ctx context.Context, storage common.Storage, key string, seen *common.Metadata, destination common.Archiver) error {
	if err := common.ValidateKey(key); err != nil {
		return fmt.Errorf("invalid key: %w", err)
	}
	ca, ok := storage.(common.ConditionalArchiver)
	if !ok {
		return fmt.Errorf("%w: not archived, the backend has no conditional archive", common.ErrNotSupported)
	}
	return ca.ArchiveIfUnmodified(ctx, key, seen.LastModified, destination)
}

// GetReplicationManager returns the replication manager for a backend if supported
func GetReplicationManager(backendName string) (common.ReplicationManager, error) {
	// Validate backend name if provided
	var storage common.Storage
	var err error

	if backendName == "" {
		storage, err = DefaultBackend()
	} else {
		if err := validation.ValidateBackendName(backendName); err != nil {
			return nil, fmt.Errorf("invalid backend name: %w", err)
		}
		storage, err = Backend(backendName)
	}

	if err != nil {
		return nil, err
	}

	// Check if backend supports replication
	replicable, ok := storage.(common.ReplicationCapable)
	if !ok {
		return nil, common.ErrReplicationNotSupported
	}

	return replicable.GetReplicationManager()
}

// ReplicationConfig contains configuration for enabling replication on a backend
type ReplicationConfig struct {
	// PolicyFilePath is the path to the replication policy file.
	// If empty, defaults to ".replication-policies.json" in the current directory.
	PolicyFilePath string

	// Interval is the interval between automatic sync operations.
	// If zero, defaults to 5 minutes.
	Interval time.Duration

	// Logger is the logger to use for replication operations.
	// If nil, a no-op logger is used.
	Logger adapters.Logger

	// AuditLog is the audit logger to use for replication operations.
	// If nil, a no-op audit logger is used.
	AuditLog auditlog.AuditLogger

	// CredentialProvider supplies the protected-memory credential handle for
	// each replication target at sync time. It is never persisted. If nil,
	// replication uses the SDK default credential chain.
	CredentialProvider replication.CredentialProvider

	// AllowClientLocalBackends permits replication policies whose source or
	// destination backend type takes a filesystem path (such as "local").
	// Policies come from the client, so such a backend could open any
	// directory the service user can read. False (the default) refuses them
	// with replication.ErrClientLocalBackend.
	AllowClientLocalBackends bool

	// RunInBackground starts a background goroutine to run periodic syncs.
	// If false, syncs must be triggered manually.
	RunInBackground bool
}

// ReplicationManagerSetter is an interface for backends that can have a replication manager set
type ReplicationManagerSetter interface {
	SetReplicationManager(rm common.ReplicationManager)
}

// EnableReplication creates and configures a replication manager for a backend.
// The backend must implement both ReplicationCapable and ReplicationManagerSetter interfaces.
// This function creates a PersistentReplicationManager using the OSFileSystem and
// attaches it to the backend.
//
// Example usage:
//
//	objstore.EnableReplication("local", &objstore.ReplicationConfig{
//	    PolicyFilePath: "/data/replication-policies.json",
//	    Interval:       10 * time.Minute,
//	    RunInBackground: true,
//	})
func EnableReplication(backendName string, config *ReplicationConfig) error {
	if config == nil {
		config = &ReplicationConfig{}
	}

	// Get the backend
	var storage common.Storage
	var err error

	if backendName == "" {
		storage, err = DefaultBackend()
	} else {
		if err := validation.ValidateBackendName(backendName); err != nil {
			return fmt.Errorf("invalid backend name: %w", err)
		}
		storage, err = Backend(backendName)
	}

	if err != nil {
		return err
	}

	// Check if backend supports setting replication manager
	setter, ok := storage.(ReplicationManagerSetter)
	if !ok {
		return fmt.Errorf("backend does not support setting replication manager")
	}

	// Set defaults
	policyFile := config.PolicyFilePath
	if policyFile == "" {
		policyFile = common.ReplicationPolicyFile
	}

	interval := config.Interval
	if interval == 0 {
		interval = 5 * time.Minute
	}

	logger := config.Logger
	if logger == nil {
		logger = adapters.NewNoOpLogger()
	}

	auditLog := config.AuditLog
	if auditLog == nil {
		auditLog = auditlog.NewNoOpAuditLogger()
	}

	// Create the replication manager with OSFileSystem
	rm, err := replication.NewPersistentReplicationManager(
		&replication.OSFileSystem{},
		policyFile,
		interval,
		logger,
		auditLog,
		replication.WithCredentialProvider(config.CredentialProvider),
		replication.WithClientLocalBackends(config.AllowClientLocalBackends),
	)
	if err != nil {
		return fmt.Errorf("failed to create replication manager: %w", err)
	}

	// Set the replication manager on the backend
	setter.SetReplicationManager(rm)

	// Start background processing if requested
	if config.RunInBackground {
		go rm.Run(context.Background())
	}

	return nil
}
