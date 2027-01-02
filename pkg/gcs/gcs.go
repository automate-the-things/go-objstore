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
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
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
	NewWriter(ctx context.Context) io.WriteCloser
	// NewAttrsWriter returns a writer whose object is created with the
	// content type, content encoding and custom metadata of attrs, in the
	// same request that uploads the data.
	NewAttrsWriter(ctx context.Context, attrs storage.ObjectAttrs) io.WriteCloser
	// NewReader returns a reader of the object. The reader reports the
	// generation it reads (see readerGeneration).
	NewReader(ctx context.Context) (io.ReadCloser, error)
	// Generation returns the handle of one generation of the object.
	Generation(gen int64) gcsObject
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
	gcsNewWriterFn      = func(o *storage.ObjectHandle, ctx context.Context) io.WriteCloser { w := o.NewWriter(ctx); return w }
	gcsNewAttrsWriterFn = func(o *storage.ObjectHandle, ctx context.Context, attrs storage.ObjectAttrs) io.WriteCloser {
		w := o.NewWriter(ctx)
		w.ContentType = attrs.ContentType
		w.ContentEncoding = attrs.ContentEncoding
		w.Metadata = attrs.Metadata
		return w
	}
	gcsNewReaderFn    = func(o *storage.ObjectHandle, ctx context.Context) (io.ReadCloser, error) { return o.NewReader(ctx) }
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
func (o objectWrapper) NewAttrsWriter(ctx context.Context, attrs storage.ObjectAttrs) io.WriteCloser {
	return gcsNewAttrsWriterFn(o.ObjectHandle, ctx, attrs)
}
func (o objectWrapper) NewReader(ctx context.Context) (io.ReadCloser, error) {
	return gcsNewReaderFn(o.ObjectHandle, ctx)
}
func (o objectWrapper) Generation(gen int64) gcsObject {
	return objectWrapper{o.ObjectHandle.Generation(gen)}
}
func (o objectWrapper) Delete(ctx context.Context) error { return gcsDeleteFn(o.ObjectHandle, ctx) }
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

// Delete removes an object from the backend.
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
	if destination == nil {
		return common.ErrArchiveDestinationNil
	}
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	// The archived copy keeps the object's client-side encryption metadata
	// (or the archive is refused when the destination cannot store it).
	ctx := context.TODO()
	obj := g.client.Bucket(g.bucket).Object(key)
	for attempt := 1; ; attempt++ {
		data, md, err := readGeneration(ctx, obj, key)
		if errors.Is(err, errGenerationReplaced) && attempt < archiveSnapshotAttempts {
			continue
		}
		if err != nil {
			return err
		}
		return common.ArchiveCopy(ctx, key, bytes.NewReader(data), md, destination)
	}
}

// archiveSnapshotAttempts bounds how often Archive starts over when the
// object is replaced between opening its data and reading its metadata.
const archiveSnapshotAttempts = 5

// errGenerationReplaced reports that the generation a reader opened was
// replaced or removed before its metadata could be read.
var errGenerationReplaced = errors.New("object generation replaced while it was read")

// errNoReaderGeneration reports a reader that does not say which generation
// of the object it reads.
var errNoReaderGeneration = errors.New("reader reports no object generation")

// generationReader is a reader that reports the object generation it reads.
type generationReader interface{ Generation() int64 }

// readerGeneration returns the generation of the object that r reads.
func readerGeneration(r io.Reader) (int64, error) {
	switch r := r.(type) {
	case *storage.Reader:
		return r.Attrs.Generation, nil
	case generationReader:
		return r.Generation(), nil
	}
	return 0, fmt.Errorf("%w: %T", errNoReaderGeneration, r)
}

// readGeneration reads one generation of key: its data and the metadata
// stored with that generation, so an archived copy never pairs one version's
// ciphertext with another version's key ID (#243). The metadata is read
// pinned to the generation the reader opened (ReaderObjectAttrs carries no
// custom metadata); when that generation is gone, the error wraps
// errGenerationReplaced and the caller starts over.
func readGeneration(ctx context.Context, obj gcsObject, key string) ([]byte, *common.Metadata, error) {
	rc, err := obj.NewReader(ctx)
	if err != nil {
		return nil, nil, objectError(err, key)
	}
	defer func() { _ = rc.Close() }()
	gen, err := readerGeneration(rc)
	if err != nil {
		return nil, nil, err
	}
	pinned := obj.Generation(gen)
	attrs, err := pinned.Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, nil, fmt.Errorf("%w: %s generation %d: %w", errGenerationReplaced, key, gen, err)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read object attributes for %s: %w", key, err)
	}
	// A metadata update between opening the reader and reading the
	// attributes changes the encryption fields without a new generation:
	// start over unless both saw one metageneration (#243).
	if mg, ok := readerMetageneration(rc); ok && mg != attrs.Metageneration {
		return nil, nil, fmt.Errorf("%w: %s generation %d metageneration %d, now %d", errGenerationReplaced, key, gen, mg, attrs.Metageneration)
	}
	md := metadataOf(attrs)
	var src io.Reader = rc
	// The copy carries the object's content encoding when it carries its
	// metadata (client-side encryption, see common.ArchiveCopy), so it must
	// hold the stored bytes, not the ones GCS decompressed on read (#243).
	if strings.EqualFold(attrs.ContentEncoding, "gzip") && clientEncrypted(md) {
		raw, ok := pinned.(rawReaderObject)
		if !ok {
			return nil, nil, fmt.Errorf("%w: %s is gzip-encoded and %T cannot read it compressed", errNoRawReader, key, pinned)
		}
		rr, err := raw.NewRawReader(ctx)
		if errors.Is(err, storage.ErrObjectNotExist) {
			return nil, nil, fmt.Errorf("%w: %s generation %d: %w", errGenerationReplaced, key, gen, err)
		}
		if err != nil {
			return nil, nil, objectError(err, key)
		}
		defer func() { _ = rr.Close() }()
		src = rr
	}
	// Buffer the data to ensure compatibility with destinations that require Content-Length
	data, err := io.ReadAll(src)
	if err != nil {
		return nil, nil, err
	}
	return data, md, nil
}

// errNoRawReader reports an object handle that cannot read the stored
// (compressed) bytes of an object.
var errNoRawReader = errors.New("object cannot be read without decompression")

// rawReaderObject is an object handle that reads the stored bytes of a
// gzip-encoded object, without decompressive transcoding.
type rawReaderObject interface {
	NewRawReader(ctx context.Context) (io.ReadCloser, error)
}

// NewRawReader reads the object with ReadCompressed(true).
func (o objectWrapper) NewRawReader(ctx context.Context) (io.ReadCloser, error) {
	return gcsNewReaderFn(o.ObjectHandle.ReadCompressed(true), ctx)
}

// clientEncrypted reports whether md carries client-side encryption
// metadata (encryption_* in any case), which the archived copy keeps.
func clientEncrypted(md *common.Metadata) bool {
	for k := range md.Custom {
		if strings.HasPrefix(strings.ToLower(k), "encryption_") {
			return true
		}
	}
	return false
}

// metagenerationReader is a reader that reports the metageneration of the
// object it reads.
type metagenerationReader interface{ Metageneration() int64 }

// readerMetageneration returns the metageneration of the object that r
// reads, when r reports it.
func readerMetageneration(r io.Reader) (int64, bool) {
	switch r := r.(type) {
	case *storage.Reader:
		return r.Attrs.Metageneration, true
	case metagenerationReader:
		return r.Metageneration(), true
	}
	return 0, false
}

// AddPolicy adds a new lifecycle policy by configuring GCS bucket lifecycle rules.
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

	// Copy existing lifecycle rules, removing any with the same ID
	var rules []storage.LifecycleRule
	if attrs.Lifecycle.Rules != nil {
		for i := range attrs.Lifecycle.Rules {
			rule := &attrs.Lifecycle.Rules[i]
			// Skip rules with the same name/condition prefix (our policy ID goes in condition)
			if len(rule.Condition.MatchesPrefix) > 0 &&
				rule.Condition.MatchesPrefix[0] == policy.Prefix &&
				rule.Condition.AgeInDays == int64(policy.Retention.Hours()/24) {
				continue
			}
			rules = append(rules, *rule)
		}
	}

	// Convert retention duration to days (minimum 1 day)
	days := int64(policy.Retention.Hours() / 24)
	if days < 1 {
		days = 1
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
			StorageClass: "ARCHIVE",
		}
	}

	rules = append(rules, newRule)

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
// identified rule's translated condition (prefix + age, the same condition
// AddPolicy writes) determines which rule(s) are removed. An id that does not
// resolve to an existing rule yields an error wrapping common.ErrPolicyNotFound.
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

	// Remove every rule matching the resolved rule's condition (prefix + age),
	// mirroring the condition AddPolicy uses to translate a policy into a rule.
	target := &attrs.Lifecycle.Rules[index]
	prefix := rulePrefix(target)
	age := target.Condition.AgeInDays

	rules := make([]storage.LifecycleRule, 0, len(attrs.Lifecycle.Rules))
	for i := range attrs.Lifecycle.Rules {
		rule := &attrs.Lifecycle.Rules[i]
		if rulePrefix(rule) == prefix && rule.Condition.AgeInDays == age {
			continue
		}
		rules = append(rules, *rule)
	}

	_, err = bucket.Update(ctx, storage.BucketAttrsToUpdate{
		Lifecycle: &storage.Lifecycle{
			Rules: rules,
		},
	})

	return err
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
			ID: fmt.Sprintf("rule-%d", i),
		}

		// Extract prefix from condition
		if len(rule.Condition.MatchesPrefix) > 0 {
			policy.Prefix = rule.Condition.MatchesPrefix[0]
		}

		// Extract retention from age condition
		if rule.Condition.AgeInDays > 0 {
			policy.Retention = time.Duration(rule.Condition.AgeInDays) * 24 * time.Hour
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
