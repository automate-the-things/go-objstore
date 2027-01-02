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
	"math"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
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

	// storageClassArchive is the storage class that an archive policy sets.
	storageClassArchive = "ARCHIVE"

	// day is the unit of the age in a lifecycle rule.
	day = 24 * time.Hour

	// missingBucketMessage is the message of the service for a call on a
	// bucket that does not exist, and missingObjectMessage the start of the one
	// for a missing object. The names of the bucket and the object follow.
	missingBucketMessage = "The specified bucket does not exist."
	missingObjectMessage = "No such object: "
)

// Small internal interfaces to enable unit tests without real GCS.
type gcsObject interface {
	NewWriter(ctx context.Context) io.WriteCloser
	// NewAttrsWriter is NewWriter with the content type, content encoding and
	// custom metadata of attrs, which the upload itself carries.
	NewAttrsWriter(ctx context.Context, attrs *storage.ObjectAttrs) io.WriteCloser
	NewReader(ctx context.Context) (io.ReadCloser, error)
	Delete(ctx context.Context) error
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
type objectWrapper struct {
	*storage.ObjectHandle
	bucket gcsBucket // the one of the object
}
type iteratorWrapper struct{ *storage.ObjectIterator }

func (c clientWrapper) Bucket(name string) gcsBucket { return bucketWrapper{c.Client.Bucket(name)} }
func (b bucketWrapper) Object(name string) gcsObject {
	return objectWrapper{b.BucketHandle.Object(name), b}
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
	gcsNewWriterFn = func(o *storage.ObjectHandle, ctx context.Context) io.WriteCloser { w := o.NewWriter(ctx); return w }
	// The reader gives back the stored bytes. Without ReadCompressed an object
	// with the content encoding gzip is unpacked on the way, which fails for an
	// encrypted one.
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

func (o objectWrapper) NewWriter(ctx context.Context) io.WriteCloser {
	return gcsNewWriterFn(o.ObjectHandle, ctx)
}
func (o objectWrapper) NewAttrsWriter(ctx context.Context, attrs *storage.ObjectAttrs) io.WriteCloser {
	w := gcsNewWriterFn(o.ObjectHandle, ctx)
	if sw, ok := w.(*storage.Writer); ok {
		sw.ContentType = attrs.ContentType
		sw.ContentEncoding = attrs.ContentEncoding
		sw.Metadata = attrs.Metadata
	}
	return w
}
func (o objectWrapper) NewReader(ctx context.Context) (io.ReadCloser, error) {
	return gcsNewReaderFn(o.ObjectHandle, ctx)
}

// Delete removes the object. A missing object is an error that wraps
// common.ErrKeyNotFound, and a missing bucket one that wraps
// common.ErrBucketNotFound.
//
// The SDK returns storage.ErrObjectNotExist for every 404, and the reason is
// "notFound" for both, so only the message of the service tells them apart. The
// whole message is compared, because the one for an object holds its key. Any
// other message, such as that of a proxy, says nothing about the object: the
// object is looked up in a listing then, because a listing without it is an
// answer of the service, and one more 404 is not. When the object is listed, or
// the listing fails, the error does not wrap common.ErrKeyNotFound, because a
// caller takes that for a delete that is done.
func (o objectWrapper) Delete(ctx context.Context) error {
	err := gcsDeleteFn(o.ObjectHandle, ctx)
	if !errors.Is(err, storage.ErrObjectNotExist) {
		return err
	}
	message := ""
	var gerr *googleapi.Error
	if errors.As(err, &gerr) {
		message = gerr.Message
	}
	switch message {
	case missingObjectMessage + o.BucketName() + "/" + o.ObjectName():
		return objectError(err, o.ObjectName())
	case missingBucketMessage:
		return fmt.Errorf("%w: %s: %w", common.ErrBucketNotFound, o.BucketName(), err)
	}
	listed, lookupErr := o.listed(ctx)
	switch {
	case errors.Is(lookupErr, storage.ErrBucketNotExist):
		return fmt.Errorf("%w: %s: %w", common.ErrBucketNotFound, o.BucketName(), err)
	case lookupErr != nil:
		return fmt.Errorf("delete %s: %w; the bucket %s cannot be listed: %w", o.ObjectName(), err, o.BucketName(), lookupErr)
	case listed:
		return fmt.Errorf("delete %s: %w; the bucket %s still has the object", o.ObjectName(), err, o.BucketName())
	}
	return objectError(err, o.ObjectName())
}

// listed reports whether a listing of the bucket has the object. The service
// lists names in lexicographic order, so the name that is the whole prefix comes
// first.
func (o objectWrapper) listed(ctx context.Context) (bool, error) {
	attrs, err := o.bucket.Objects(ctx, &storage.Query{
		Prefix:     o.ObjectName(),
		Projection: storage.ProjectionNoACL,
	}).Next()
	if errors.Is(err, iterator.Done) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return attrs.Name == o.ObjectName(), nil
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

// Put stores an object in the backend.
func (g *GCS) Put(key string, data io.Reader) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	w := g.client.Bucket(g.bucket).Object(key).NewWriter(context.Background())
	if _, err := io.Copy(w, data); err != nil {
		// Close the writer to release resources; ignore the close error since
		// the copy error is the primary failure.
		_ = w.Close()
		return err
	}
	return w.Close()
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

// Delete removes an object from the backend. A missing key returns an error
// that wraps common.ErrKeyNotFound, and a missing bucket one that wraps
// common.ErrBucketNotFound.
func (g *GCS) Delete(key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	return g.client.Bucket(g.bucket).Object(key).Delete(context.Background())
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

// AddPolicy adds a new lifecycle policy by configuring GCS bucket lifecycle rules.
// GCS counts whole days, so the retention is rounded up to whole days: the rule
// never acts before the retention has passed. Two retentions that round up to
// the same day count are one rule. Earlier versions cut the retention to whole
// days. When the bucket has a rule for the prefix and the cut age, it can be the
// earlier rule of this policy or a rule of its own, so AddPolicy returns an error
// and leaves the bucket as it is. It does the same when a retention that was
// rounded up meets a rule of the other action for the same prefix and age: only
// a retention of whole days replaces that rule.
func (g *GCS) AddPolicy(policy common.LifecyclePolicy) error {
	if policy.ID == "" {
		return common.ErrInvalidPolicy
	}
	if policy.Action != actionDelete && policy.Action != lifecycleActionArchive {
		return common.ErrInvalidPolicy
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

	// Create new lifecycle rule based on action
	days := retentionDays(policy.Retention)
	newRule := storage.LifecycleRule{Condition: policyCondition(days, policy.Prefix)}
	if cut := max(int64(policy.Retention/day), 1); cut != days {
		if err := refuseCutRule(attrs.Lifecycle.Rules, cut, policy); err != nil {
			return err
		}
	}
	rounded := policy.Retention != time.Duration(days)*day

	switch policy.Action {
	case "delete":
		newRule.Action = storage.LifecycleAction{
			Type: storage.DeleteAction,
		}
	case lifecycleActionArchive:
		// Transition to Archive storage class
		newRule.Action = storage.LifecycleAction{
			Type:         storage.SetStorageClassAction,
			StorageClass: storageClassArchive,
		}
	}

	// The ID of a policy is the index of its rule, so the rule that an earlier
	// AddPolicy wrote for this prefix and age is replaced where it is, as is each
	// duplicate of it. A rule that covers more, or less, stays.
	rules := slices.Clone(attrs.Lifecycle.Rules)
	replaced := false
	for i := range rules {
		if isPolicyRule(&rules[i], &newRule.Condition) {
			if rounded && rules[i].Action != newRule.Action {
				return fmt.Errorf("%w: lifecycle policy rule-%d for the prefix %q and an age of %d days has another action, "+
					"and the retention %v is that age only when it is rounded up: "+
					"remove that policy first, or use a retention of whole days",
					common.ErrAlreadyExists, i, policy.Prefix, days, policy.Retention)
			}
			rules[i] = newRule
			replaced = true
		}
	}
	if !replaced {
		rules = append(rules, newRule)
	}

	// Update the bucket with the new lifecycle configuration
	_, err = bucket.Update(ctx, storage.BucketAttrsToUpdate{
		Lifecycle: &storage.Lifecycle{
			Rules: rules,
		},
	})

	return err
}

// RemovePolicy removes a lifecycle policy by updating GCS bucket lifecycle rules.
// GCS lifecycle rules carry no identifiers, so the id must follow the
// "rule-<index>" scheme that GetPolicies uses to synthesize policy IDs. The
// identified rule is removed and every other rule stays, also one with the same
// prefix and age. An id that does not resolve to an existing rule yields an error
// wrapping common.ErrPolicyNotFound.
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
		if fmt.Sprintf("rule-%d", i) == id {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("%w: %s", common.ErrPolicyNotFound, id)
	}

	// Only the resolved rule goes. GetPolicies gives every other rule an ID of its
	// own, also one with the same condition.
	rules := slices.Delete(slices.Clone(attrs.Lifecycle.Rules), index, index+1)

	_, err = bucket.Update(ctx, storage.BucketAttrsToUpdate{
		Lifecycle: &storage.Lifecycle{
			Rules: rules,
		},
	})

	return err
}

// retentionDays returns a retention in whole days, rounded up, and at least one.
func retentionDays(retention time.Duration) int64 {
	days := int64(retention / day)
	if retention%day > 0 {
		days++
	}
	return max(days, 1)
}

// daysRetention returns the retention of a rule's age. An age that is longer
// than a time.Duration can hold gives the longest one.
func daysRetention(days int64) time.Duration {
	if days > int64(math.MaxInt64/day) {
		return math.MaxInt64
	}
	return time.Duration(days) * day
}

// policyCondition returns the condition of the rule that AddPolicy writes for a
// prefix and an age, which is at least one day.
func policyCondition(days int64, prefix string) storage.LifecycleCondition {
	return storage.LifecycleCondition{AgeInDays: days, MatchesPrefix: []string{prefix}}
}

// isPolicyRule reports whether a rule has an action that AddPolicy writes and
// exactly the given condition, with no further prefix and no further test.
func isPolicyRule(rule *storage.LifecycleRule, condition *storage.LifecycleCondition) bool {
	switch rule.Action {
	case storage.LifecycleAction{Type: storage.DeleteAction},
		storage.LifecycleAction{Type: storage.SetStorageClassAction, StorageClass: storageClassArchive}:
		return reflect.DeepEqual(&rule.Condition, condition)
	default:
		return false
	}
}

// refuseCutRule returns an error when the rules hold one that a policy has
// written for the prefix of the given policy and its retention cut to days.
func refuseCutRule(rules []storage.LifecycleRule, days int64, policy common.LifecyclePolicy) error {
	condition := policyCondition(days, policy.Prefix)
	for i := range rules {
		if isPolicyRule(&rules[i], &condition) {
			return fmt.Errorf("%w: lifecycle policy rule-%d for the prefix %q and an age of %d days, "+
				"which an earlier version can have written for the retention %v: "+
				"remove that policy first, or use a retention of whole days",
				common.ErrAlreadyExists, i, policy.Prefix, days, policy.Retention)
		}
	}
	return nil
}

// rulePrefix returns the first prefix of a lifecycle rule condition, or the
// empty string when the rule has no prefix condition.
func rulePrefix(rule *storage.LifecycleRule) string {
	if len(rule.Condition.MatchesPrefix) > 0 {
		return rule.Condition.MatchesPrefix[0]
	}
	return ""
}

// GetPolicies returns all lifecycle policies by fetching GCS bucket lifecycle rules.
func (g *GCS) GetPolicies() ([]common.LifecyclePolicy, error) {
	g.policiesMutex.RLock()
	defer g.policiesMutex.RUnlock()

	ctx := context.Background()
	bucket := g.client.Bucket(g.bucket)

	// Get bucket attributes including lifecycle rules
	attrs, err := bucket.Attrs(ctx)
	if err != nil {
		return nil, err
	}

	// If no lifecycle rules exist, return empty list
	if attrs.Lifecycle.Rules == nil {
		return []common.LifecyclePolicy{}, nil
	}

	// Convert GCS lifecycle rules to common.LifecyclePolicy
	policies := make([]common.LifecyclePolicy, 0, len(attrs.Lifecycle.Rules))
	for i := range attrs.Lifecycle.Rules {
		rule := &attrs.Lifecycle.Rules[i]
		policy := common.LifecyclePolicy{
			// GCS doesn't have rule IDs, so we use index as ID
			ID:     fmt.Sprintf("rule-%d", i),
			Prefix: rulePrefix(rule),
		}

		// Extract retention from age condition
		if rule.Condition.AgeInDays > 0 {
			policy.Retention = daysRetention(rule.Condition.AgeInDays)
		}

		// Determine action
		switch rule.Action.Type {
		case storage.DeleteAction:
			policy.Action = "delete"
		case storage.SetStorageClassAction:
			policy.Action = lifecycleActionArchive
		default:
			// Skip rules we don't understand
			continue
		}

		policies = append(policies, policy)
	}

	return policies, nil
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
