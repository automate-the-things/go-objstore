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

//go:build gcpstorage

package gcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

// Constants
const (
	actionDelete = "delete"
)

const (
	lifecycleActionArchive = "archive"
)

// Small internal interfaces to enable unit tests without real GCS.
type gcsObject interface {
	// NewWriter replaces the object. A non-nil attrs sets its content type,
	// content encoding and custom metadata.
	NewWriter(ctx context.Context, attrs *storage.ObjectAttrs) io.WriteCloser
	NewReader(ctx context.Context) (io.ReadCloser, error)
	Delete(ctx context.Context) error
	// DeleteIfUnchanged deletes the object only if it still has both numbers,
	// which are above zero.
	DeleteIfUnchanged(ctx context.Context, generation, metageneration int64) error
	Attrs(ctx context.Context) (*storage.ObjectAttrs, error)
	Update(ctx context.Context, uattrs storage.ObjectAttrsToUpdate) (*storage.ObjectAttrs, error)
}

type gcsBucket interface {
	Object(name string) gcsObject
	Objects(ctx context.Context, query *storage.Query) gcsIterator
	Attrs(ctx context.Context) (*storage.BucketAttrs, error)
	Update(ctx context.Context, uattrs storage.BucketAttrsToUpdate) (*storage.BucketAttrs, error)
}

type gcsIterator interface {
	Next() (*storage.ObjectAttrs, error)
}

type gcsClient interface {
	Bucket(name string) gcsBucket
}

type clientWrapper struct{ *storage.Client }
type bucketWrapper struct{ *storage.BucketHandle }
type objectWrapper struct{ *storage.ObjectHandle }
type iteratorWrapper struct{ *storage.ObjectIterator }

func (c clientWrapper) Bucket(name string) gcsBucket { return bucketWrapper{c.Client.Bucket(name)} }
func (b bucketWrapper) Object(name string) gcsObject {
	return objectWrapper{b.BucketHandle.Object(name)}
}
func (b bucketWrapper) Objects(ctx context.Context, query *storage.Query) gcsIterator {
	return iteratorWrapper{b.BucketHandle.Objects(ctx, query)}
}
func (b bucketWrapper) Attrs(ctx context.Context) (*storage.BucketAttrs, error) {
	return gcsGetBucketAttrsFn(ctx, b.BucketHandle)
}
func (b bucketWrapper) Update(ctx context.Context, uattrs storage.BucketAttrsToUpdate) (*storage.BucketAttrs, error) {
	return gcsUpdateBucketFn(ctx, b.BucketHandle, uattrs)
}
func (i iteratorWrapper) Next() (*storage.ObjectAttrs, error) {
	return i.ObjectIterator.Next()
}

// Function variables to enable unit testing without real network I/O.
var (
	gcsNewWriterFn = func(o *storage.ObjectHandle, ctx context.Context, attrs *storage.ObjectAttrs) io.WriteCloser {
		w := o.NewWriter(ctx)
		if attrs != nil {
			w.ContentType, w.ContentEncoding, w.Metadata = attrs.ContentType, attrs.ContentEncoding, attrs.Metadata
		}
		return w
	}
	// The bytes come back as they are stored: an object with the content
	// encoding gzip is not decompressed, and one that holds ciphertext could
	// not be.
	gcsNewReaderFn = func(o *storage.ObjectHandle, ctx context.Context) (io.ReadCloser, error) {
		return o.ReadCompressed(true).NewReader(ctx)
	}
	gcsDeleteFn       = func(o *storage.ObjectHandle, ctx context.Context) error { return o.Delete(ctx) }
	gcsAttrsFn        = func(o *storage.ObjectHandle, ctx context.Context) (*storage.ObjectAttrs, error) { return o.Attrs(ctx) }
	gcsUpdateObjectFn = func(o *storage.ObjectHandle, ctx context.Context, uattrs storage.ObjectAttrsToUpdate) (*storage.ObjectAttrs, error) {
		return o.Update(ctx, uattrs)
	}
	gcsGetBucketAttrsFn = func(ctx context.Context, b *storage.BucketHandle) (*storage.BucketAttrs, error) { return b.Attrs(ctx) }
	gcsUpdateBucketFn   = func(ctx context.Context, b *storage.BucketHandle, uattrs storage.BucketAttrsToUpdate) (*storage.BucketAttrs, error) {
		return b.Update(ctx, uattrs)
	}
)

func (o objectWrapper) NewWriter(ctx context.Context, attrs *storage.ObjectAttrs) io.WriteCloser {
	return gcsNewWriterFn(o.ObjectHandle, ctx, attrs)
}
func (o objectWrapper) NewReader(ctx context.Context) (io.ReadCloser, error) {
	return gcsNewReaderFn(o.ObjectHandle, ctx)
}
func (o objectWrapper) Delete(ctx context.Context) error { return gcsDeleteFn(o.ObjectHandle, ctx) }
func (o objectWrapper) DeleteIfUnchanged(ctx context.Context, generation, metageneration int64) error {
	return gcsDeleteFn(o.If(storage.Conditions{GenerationMatch: generation, MetagenerationMatch: metageneration}), ctx)
}
func (o objectWrapper) Attrs(ctx context.Context) (*storage.ObjectAttrs, error) {
	return gcsAttrsFn(o.ObjectHandle, ctx)
}
func (o objectWrapper) Update(ctx context.Context, uattrs storage.ObjectAttrsToUpdate) (*storage.ObjectAttrs, error) {
	return gcsUpdateObjectFn(o.ObjectHandle, ctx, uattrs)
}

// GCS is a storage backend that stores files in Google Cloud Storage.
type GCS struct {
	client             gcsClient
	bucket             string
	project            string        // the project that owns the buckets this provider creates
	multipartExpiry    time.Duration // zero means multipart.DefaultExpiry
	policiesMutex      sync.RWMutex
	replicationManager common.ReplicationManager
}

var gcsNewClient = func(ctx context.Context) (*storage.Client, error) { return storage.NewClient(ctx) }

// New creates a new GCS storage backend.
func New() common.Storage {
	return &GCS{}
}

// Configure sets up the backend with the necessary settings. The client uses
// Google application default credentials, so creds is not read; a credential
// entry in settings is an error.
func (g *GCS) Configure(settings map[string]string, _ common.Credentials) error {
	g.bucket = settings["bucket"]
	if g.bucket == "" {
		return common.ErrBucketNotSet
	}
	return g.configureClient(settings)
}

// NewManager returns a GCS that manages buckets of a project and is bound to
// no bucket of its own. The project setting is required.
func NewManager(settings map[string]string) (*GCS, error) {
	if settings["project"] == "" {
		return nil, common.ErrProjectNotSet
	}
	g := &GCS{}
	if err := g.configureClient(settings); err != nil {
		return nil, err
	}
	return g, nil
}

// configureClient reads the settings that do not name a bucket and creates the
// client.
func (g *GCS) configureClient(settings map[string]string) error {
	if err := common.RejectCredentialSettings(settings); err != nil {
		return err
	}
	expiry, err := multipart.ParseExpiry(settings)
	if err != nil {
		return err
	}
	g.project = settings["project"]
	g.multipartExpiry = expiry
	if g.client != nil {
		return nil
	}
	// Allow skipping client creation for testing
	if settings["skip_client"] == "true" {
		return nil
	}
	ctx := context.Background()
	client, err := gcsNewClient(ctx)
	if err != nil {
		return err
	}
	g.client = clientWrapper{client}
	return nil
}

// Put stores an object in the backend. If data ends with an error, nothing is
// stored and that error is returned.
func (g *GCS) Put(key string, data io.Reader) error {
	return g.PutWithContext(context.Background(), key, data)
}

// Get retrieves an object from the backend. A missing key returns an error
// that wraps common.ErrKeyNotFound.
func (g *GCS) Get(key string) (io.ReadCloser, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	r, err := g.client.Bucket(g.bucket).Object(key).NewReader(context.Background())
	if err != nil {
		return nil, objectError(err, key)
	}
	return r, nil
}

// objectError maps storage.ErrObjectNotExist to common.ErrKeyNotFound,
// keeping the SDK error in the chain. Any other error, and nil, is returned
// unchanged.
func objectError(err error, key string) error {
	if errors.Is(err, storage.ErrObjectNotExist) {
		return fmt.Errorf("%w: %s: %w", common.ErrKeyNotFound, key, err)
	}
	return err
}

// Delete removes an object from the backend.
func (g *GCS) Delete(key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	return g.client.Bucket(g.bucket).Object(key).Delete(context.Background())
}

// DeleteIfUnmodified implements common.ConditionalDeleter. It deletes key if its
// LastModified still equals lastModified and Cloud Storage finds the generation
// and the metageneration read with that time at the moment of the delete.
func (g *GCS) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	obj := g.client.Bucket(g.bucket).Object(key)
	attrs, err := obj.Attrs(ctx)
	if err != nil {
		return objectError(err, key)
	}
	if !attrs.Updated.Equal(lastModified) {
		return fmt.Errorf("%w: %s", common.ErrObjectChanged, key)
	}
	if attrs.Generation <= 0 || attrs.Metageneration <= 0 {
		// The client sends no condition for a number that is zero.
		return fmt.Errorf("%w: the service gave no revision of %s to delete it by", common.ErrNotSupported, key)
	}
	err = obj.DeleteIfUnchanged(ctx, attrs.Generation, attrs.Metageneration)
	if preconditionFailed(err) {
		return fmt.Errorf("%w: %s: %w", common.ErrObjectChanged, key, err)
	}
	return objectError(err, key)
}

// preconditionFailed reports whether err is the answer of Cloud Storage to a
// call whose condition does not hold.
func preconditionFailed(err error) bool {
	var refused *googleapi.Error
	return errors.As(err, &refused) && refused.Code == http.StatusPreconditionFailed
}

// List returns a list of keys that start with the given prefix.
func (g *GCS) List(prefix string) ([]string, error) {
	// Pre-allocate with reasonable capacity to reduce allocations
	keys := make([]string, 0, 100)
	ctx := context.Background()

	query := &storage.Query{
		Prefix: prefix,
	}

	it := g.client.Bucket(g.bucket).Objects(ctx, query)

	for {
		attrs, err := it.Next()
		if err == iterator.Done { //nolint:err113 // iterator.Done is the standard sentinel error for GCS iterators
			break
		}
		if err != nil {
			return nil, err
		}
		if staged(attrs.Name) {
			continue
		}

		keys = append(keys, attrs.Name)
	}

	return keys, nil
}

func (g *GCS) Archive(key string, destination common.Archiver) error {
	rc, err := g.Get(key)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	// Buffer the data to ensure compatibility with destinations that require Content-Length
	data, err := io.ReadAll(rc)
	if err != nil {
		return err
	}

	return destination.Put(key, bytes.NewReader(data))
}

// archiveStorageClass is the class an archive policy moves objects to.
const archiveStorageClass = "ARCHIVE"

// AddPolicy adds a new lifecycle policy by configuring GCS bucket lifecycle rules.
// It changes nothing and returns an error that wraps common.ErrObjectChanged when
// another client changed the bucket's metadata during the call.
func (g *GCS) AddPolicy(policy common.LifecyclePolicy) error {
	if err := policy.ValidateWritable(); err != nil {
		return err
	}

	g.policiesMutex.Lock()
	defer g.policiesMutex.Unlock()

	ctx := context.Background()
	bucket := g.client.Bucket(g.bucket)

	// Get current bucket attributes
	attrs, err := bucket.Attrs(ctx)
	if err != nil {
		return err
	}

	// The provider counts whole days. Rounded up, the rule never acts earlier
	// than the policy asks.
	days := int64((policy.Retention-1)/(24*time.Hour)) + 1

	// Copy existing lifecycle rules, removing any with the same ID
	var rules []storage.LifecycleRule
	if attrs.Lifecycle.Rules != nil {
		for i := range attrs.Lifecycle.Rules {
			rule := &attrs.Lifecycle.Rules[i]
			_, whole, known := rulePolicy(i, rule)
			// Skip rules with the same name/condition prefix (our policy ID goes in condition)
			same := rulePrefix(rule) == policy.Prefix &&
				rule.Condition.AgeInDays == days
			// A policy that comes back with the ID or the condition of a rule
			// it does not state in full would replace that rule or stand
			// beside it, without the rule's other conditions. A rule whose
			// action no policy can name is known by its ID alone.
			if !whole && (ruleID(i) == policy.ID || same && known) {
				return fmt.Errorf("%w: %q", common.ErrProviderOnlyPolicy, policy.ID)
			}
			if same && known && len(rule.Condition.MatchesPrefix) > 0 {
				continue
			}
			rules = append(rules, *rule)
		}
	}

	// Create new lifecycle rule based on action
	newRule := storage.LifecycleRule{
		Condition: storage.LifecycleCondition{
			AgeInDays:     days,
			MatchesPrefix: []string{policy.Prefix},
		},
	}

	switch policy.Action {
	case "delete":
		newRule.Action = storage.LifecycleAction{
			Type: storage.DeleteAction,
		}
	case lifecycleActionArchive:
		// Transition to Archive storage class
		newRule.Action = storage.LifecycleAction{
			Type:         storage.SetStorageClassAction,
			StorageClass: archiveStorageClass,
		}
	}

	rules = append(rules, newRule)

	return replaceRules(ctx, bucket, attrs, rules)
}

// replaceRules writes rules as all the lifecycle rules of the bucket, if its
// metadata still is what the caller read as attrs. Another client may have
// changed the rules since, and the write would undo that. It then changes
// nothing and returns an error that wraps common.ErrObjectChanged.
func replaceRules(ctx context.Context, bucket gcsBucket, attrs *storage.BucketAttrs, rules []storage.LifecycleRule) error {
	if handle, ok := bucket.(bucketWrapper); ok {
		bucket = bucketWrapper{handle.If(storage.BucketConditions{MetagenerationMatch: attrs.MetaGeneration})}
	}
	_, err := bucket.Update(ctx, storage.BucketAttrsToUpdate{
		Lifecycle: &storage.Lifecycle{
			Rules: rules,
		},
	})
	if preconditionFailed(err) {
		return fmt.Errorf("%w: the bucket was changed after its lifecycle rules were read, so they stay as they are: %w",
			common.ErrObjectChanged, err)
	}
	return err
}

// RemovePolicy removes a lifecycle policy by updating GCS bucket lifecycle rules.
// GCS lifecycle rules carry no identifiers, so the id must follow the
// "rule-<index>" scheme that GetPolicies uses to synthesize policy IDs. Only the
// rule with that index is removed. An id that does not resolve to an existing
// rule yields an error wrapping common.ErrPolicyNotFound. It changes nothing and
// returns an error that wraps common.ErrObjectChanged when another client changed
// the bucket's metadata during the call.
func (g *GCS) RemovePolicy(id string) error {
	g.policiesMutex.Lock()
	defer g.policiesMutex.Unlock()

	ctx := context.Background()
	bucket := g.client.Bucket(g.bucket)

	// Get current bucket attributes
	attrs, err := bucket.Attrs(ctx)
	if err != nil {
		return err
	}

	// Resolve the id to a rule using the same "rule-<index>" scheme as GetPolicies.
	index := -1
	for i := range attrs.Lifecycle.Rules {
		if ruleID(i) == id {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("%w: %s", common.ErrPolicyNotFound, id)
	}

	// Another rule can have the same prefix and age, such as the cleanup of
	// unfinished uploads. Only the rule the id names goes.
	rules := slices.Delete(slices.Clone(attrs.Lifecycle.Rules), index, index+1)

	return replaceRules(ctx, bucket, attrs, rules)
}

// rulePrefix returns the first prefix of a lifecycle rule condition, or the
// empty string when the rule has no prefix condition.
func rulePrefix(rule *storage.LifecycleRule) string {
	if len(rule.Condition.MatchesPrefix) > 0 {
		return rule.Condition.MatchesPrefix[0]
	}
	return ""
}

// ruleID returns the ID of the bucket's rule number i. GCS rules have no ID of
// their own.
func ruleID(i int) string { return fmt.Sprintf("rule-%d", i) }

// rulePolicy returns the lifecycle policy of the bucket's rule number i. known
// is false for a rule whose action a policy cannot name. whole tells whether
// the policy states the rule in full, so that AddPolicy would write the same
// rule for it.
func rulePolicy(i int, rule *storage.LifecycleRule) (policy common.LifecyclePolicy, whole, known bool) {
	policy = common.LifecyclePolicy{
		ID:     ruleID(i),
		Prefix: rulePrefix(rule),
	}

	// A policy holds one prefix and an age. A rule with any other condition is
	// left to GCS.
	rest := rule.Condition
	var err error
	policy.Retention, err = lifecycle.RetentionFromDays(rest.AgeInDays)
	whole = err == nil && len(rest.MatchesPrefix) <= 1
	rest.MatchesPrefix, rest.AgeInDays = nil, 0
	whole = whole && reflect.ValueOf(rest).IsZero()

	switch rule.Action.Type {
	case storage.DeleteAction:
		policy.Action = actionDelete
	case storage.SetStorageClassAction:
		policy.Action = lifecycleActionArchive
		// AddPolicy writes the archive class and no other.
		whole = whole && rule.Action.StorageClass == archiveStorageClass
	default:
		return common.LifecyclePolicy{}, false, false
	}
	return policy, whole, true
}

// GetPolicies returns all lifecycle policies by fetching GCS bucket lifecycle rules.
// The read ends with context.DeadlineExceeded when GCS gives no answer within a
// minute.
func (g *GCS) GetPolicies() ([]common.LifecyclePolicy, error) {
	policies, _, err := g.lifecycleRules()
	return policies, err
}

func init() {
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		// An unexported method is found on a type that embeds *GCS too.
		if source, ok := v.(interface {
			ruleReader() providerrule.Reader[common.LifecyclePolicy]
		}); ok {
			return source.ruleReader()
		}
		return nil
	})
	providerrule.RegisterSource(func(v any) *providerrule.Source[common.LifecyclePolicy] {
		if source, ok := v.(interface {
			ruleSource() *providerrule.Source[common.LifecyclePolicy]
		}); ok {
			return source.ruleSource()
		}
		return nil
	})
}

func (g *GCS) ruleReader() providerrule.Reader[common.LifecyclePolicy] { return g.lifecycleRules }

func (g *GCS) ruleSource() *providerrule.Source[common.LifecyclePolicy] {
	return &providerrule.Source[common.LifecyclePolicy]{Store: g, Read: g.lifecycleRulesContext}
}

// lifecycleRules is lifecycleRulesContext with a limit of its own.
func (g *GCS) lifecycleRules() (policies []common.LifecyclePolicy, providerOnly []string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), providerrule.ReadLimit)
	defer cancel()
	return g.lifecycleRulesContext(ctx)
}

// lifecycleRulesContext returns what GetPolicies does, and the IDs of the rules
// only GCS can apply: those a policy does not state in full, and those with an
// action no policy can name, which are not among the policies. The wait for the
// lock and the call of GCS end with ctx.
func (g *GCS) lifecycleRulesContext(ctx context.Context) (policies []common.LifecyclePolicy, providerOnly []string, err error) {
	if err := policyrev.Poll(ctx, g.policiesMutex.TryRLock); err != nil {
		return nil, nil, err
	}
	defer g.policiesMutex.RUnlock()

	bucket := g.client.Bucket(g.bucket)

	// Get bucket attributes including lifecycle rules
	attrs, err := bucket.Attrs(ctx)
	if err != nil {
		return nil, nil, err
	}

	// If no lifecycle rules exist, return empty list
	if attrs.Lifecycle.Rules == nil {
		return []common.LifecyclePolicy{}, nil, nil
	}

	// Convert GCS lifecycle rules to common.LifecyclePolicy
	policies = make([]common.LifecyclePolicy, 0, len(attrs.Lifecycle.Rules))
	for i := range attrs.Lifecycle.Rules {
		policy, whole, known := rulePolicy(i, &attrs.Lifecycle.Rules[i])
		if known {
			if !whole {
				providerrule.Mark(&policy)
			}
			policies = append(policies, policy)
		}
		if !whole {
			providerOnly = append(providerOnly, ruleID(i))
		}
	}

	return policies, providerOnly, nil
}

// GetReplicationManager returns the replication manager for this backend.
// This method implements the common.ReplicationCapable interface.
func (g *GCS) GetReplicationManager() (common.ReplicationManager, error) {
	if g.replicationManager == nil {
		return nil, common.ErrReplicationNotSupported
	}
	return g.replicationManager, nil
}

// SetReplicationManager allows manually setting a replication manager.
// This is useful for testing or when you want to share a replication manager
// across multiple backends.
func (g *GCS) SetReplicationManager(rm common.ReplicationManager) {
	g.replicationManager = rm
}
