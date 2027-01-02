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

//go:build awss3

//nolint:gocritic,staticcheck // Style suggestions not critical for S3 storage implementation

package s3

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"                  //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/aws/credentials"      //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/aws/session"          //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/service/s3"           //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/service/s3/s3iface"   //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/service/s3/s3manager" //nolint:staticcheck // Using v1 SDK, migration to v2 planned
)

// Constants
const (
	actionDelete  = "delete"
	actionArchive = "archive"
)

type s3Uploader interface {
	Upload(input *s3manager.UploadInput, options ...func(*s3manager.Uploader)) (*s3manager.UploadOutput, error)
}

var s3managerNewUploaderWithClient = func(c s3iface.S3API, options ...func(*s3manager.Uploader)) s3Uploader {
	return s3manager.NewUploaderWithClient(c, options...)
}

// S3 is a storage backend that stores files in Amazon S3.
type S3 struct {
	svc                s3iface.S3API
	bucket             string
	region             string
	multipartExpiry    time.Duration // zero means multipart.DefaultExpiry
	policiesMutex      sync.RWMutex
	replicationManager common.ReplicationManager
}

// New creates a new S3 storage backend.
func New() common.Storage {
	return &S3{}
}

// Configure sets up the backend with the necessary settings. The access key
// and secret key come from creds, never from settings; with a zero creds the
// SDK's default credential chain applies.
func (s *S3) Configure(settings map[string]string, creds common.Credentials) error {
	if err := common.RejectCredentialSettings(settings); err != nil {
		return err
	}
	s.bucket = settings["bucket"]
	if s.bucket == "" {
		return common.ErrBucketNotSet
	}
	return s.configureClient(settings, creds)
}

// NewManager returns an S3 that manages buckets and has no bucket of its own,
// so the bucket setting is not required. Bucket returns the Storage of a
// bucket that reuses the manager's client and credentials.
func NewManager(settings map[string]string, creds common.Credentials) (*S3, error) {
	if err := common.RejectCredentialSettings(settings); err != nil {
		return nil, err
	}
	s := &S3{}
	if err := s.configureClient(settings, creds); err != nil {
		return nil, err
	}
	return s, nil
}

// configureClient builds the client from the region and endpoint settings and
// the credential handles, and reads the multipartExpiry setting. The handles
// are opened only to build the SDK credential and are not retained.
func (s *S3) configureClient(settings map[string]string, creds common.Credentials) error {
	expiry, err := multipart.ParseExpiry(settings)
	if err != nil {
		return err
	}
	s.region = settings["region"]
	s.multipartExpiry = expiry

	cfg := &aws.Config{
		Region: aws.String(settings["region"]),
	}
	if ep := settings["endpoint"]; ep != "" {
		cfg.Endpoint = aws.String(ep)
		cfg.S3ForcePathStyle = aws.Bool(settings["forcePathStyle"] == "true")
	}
	if !creds.IsZero() {
		if creds.Key == nil {
			return common.ErrAccessKeyNotSet
		}
		if creds.Secret == nil {
			return common.ErrSecretKeyNotSet
		}
		err := creds.Open(func(key, secret []byte) error {
			cfg.Credentials = credentials.NewStaticCredentials(string(key), string(secret), "")
			return nil
		})
		if err != nil {
			return err
		}
	}

	sess, err := session.NewSession(cfg)
	if err != nil {
		return err
	}

	s.svc = s3.New(sess)
	return nil
}

// Put stores an object in the backend.
func (s *S3) Put(key string, data io.Reader) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	_, err := s.svc.PutObject(&s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
		Body:   aws.ReadSeekCloser(data),
	})
	return err
}

// Get retrieves an object from the backend. A missing key returns an error
// that wraps common.ErrKeyNotFound.
func (s *S3) Get(key string) (io.ReadCloser, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	result, err := s.svc.GetObject(&s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, objectError(err, key)
	}
	return result.Body, nil
}

// Delete removes an object from the backend.
func (s *S3) Delete(key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	_, err := s.svc.DeleteObject(&s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	return err
}

// List returns a list of keys that start with the given prefix.
func (s *S3) List(prefix string) ([]string, error) {
	// Pre-allocate with reasonable capacity to reduce allocations
	keys := make([]string, 0, 100)
	var continuationToken *string

	for {
		input := &s3.ListObjectsV2Input{
			Bucket: aws.String(s.bucket),
			Prefix: aws.String(prefix),
		}

		if continuationToken != nil {
			input.ContinuationToken = continuationToken
		}

		result, err := s.svc.ListObjectsV2(input)
		if err != nil {
			return nil, err
		}

		for _, obj := range result.Contents {
			if obj.Key != nil {
				keys = append(keys, *obj.Key)
			}
		}

		if !aws.BoolValue(result.IsTruncated) {
			break
		}

		continuationToken = result.NextContinuationToken
	}

	return keys, nil
}

// Archive copies an object to another backend for archival.
func (s *S3) Archive(key string, destination common.Archiver) error {
	rc, err := s.Get(key)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	return destination.Put(key, rc)
}

// AddPolicy adds a new lifecycle policy by configuring S3 bucket lifecycle rules.
func (s *S3) AddPolicy(policy common.LifecyclePolicy) error {
	if err := common.RefuseKeepNewest(policy, "s3"); err != nil {
		return err
	}
	if policy.ID == "" {
		return common.ErrInvalidPolicy
	}
	if policy.Action != actionDelete && policy.Action != actionArchive {
		return common.ErrInvalidPolicy
	}
	if err := policy.ValidateWritable(); err != nil {
		return err
	}

	s.policiesMutex.Lock()
	defer s.policiesMutex.Unlock()

	// Get existing lifecycle configuration
	existingConfig, err := s.svc.GetBucketLifecycleConfiguration(&s3.GetBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
	})

	var rules []*s3.LifecycleRule
	if err != nil {
		// If no lifecycle configuration exists, start with empty rules
		if !isNoSuchLifecycleConfiguration(err) {
			return err
		}
		rules = []*s3.LifecycleRule{}
	} else {
		// Remove existing rule with same ID if it exists
		for _, rule := range existingConfig.Rules {
			if rule.ID == nil || *rule.ID != policy.ID {
				rules = append(rules, rule)
				continue
			}
			// The new rule would lose what a policy does not hold.
			if _, whole, _ := rulePolicy(rule); !whole {
				return fmt.Errorf("%w: %q", common.ErrProviderOnlyPolicy, policy.ID)
			}
		}
	}

	// Convert retention duration to days (minimum 1 day)
	days := int64(policy.Retention.Hours() / 24)
	if days < 1 {
		days = 1
	}

	// Create new lifecycle rule based on action
	rule := &s3.LifecycleRule{
		ID:     aws.String(policy.ID),
		Status: aws.String("Enabled"),
		Filter: &s3.LifecycleRuleFilter{
			Prefix: aws.String(policy.Prefix),
		},
	}

	if policy.Action == "delete" {
		rule.Expiration = &s3.LifecycleExpiration{
			Days: aws.Int64(days),
		}
	} else if policy.Action == "archive" {
		rule.Transitions = []*s3.Transition{
			{
				Days:         aws.Int64(days),
				StorageClass: aws.String(s3.TransitionStorageClassGlacier),
			},
		}
	}

	rules = append(rules, rule)

	// Put the updated lifecycle configuration
	_, err = s.svc.PutBucketLifecycleConfiguration(&s3.PutBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
		LifecycleConfiguration: &s3.BucketLifecycleConfiguration{
			Rules: rules,
		},
	})

	return err
}

// RemovePolicy removes a lifecycle policy by updating S3 bucket lifecycle rules.
func (s *S3) RemovePolicy(id string) error {
	s.policiesMutex.Lock()
	defer s.policiesMutex.Unlock()

	// Get existing lifecycle configuration
	existingConfig, err := s.svc.GetBucketLifecycleConfiguration(&s3.GetBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
	})

	if err != nil {
		// If no lifecycle configuration exists, nothing to remove
		if isNoSuchLifecycleConfiguration(err) {
			return nil
		}
		return err
	}

	// Filter out the rule with the given ID
	var rules []*s3.LifecycleRule
	for _, rule := range existingConfig.Rules {
		// S3 allows a rule without an ID. It is never the one to remove.
		if rule.ID == nil || *rule.ID != id {
			rules = append(rules, rule)
		}
	}

	// Without a match there is nothing to write.
	if len(rules) == len(existingConfig.Rules) {
		return nil
	}

	// If no rules left, delete the lifecycle configuration entirely
	if len(rules) == 0 {
		_, err = s.svc.DeleteBucketLifecycle(&s3.DeleteBucketLifecycleInput{
			Bucket: aws.String(s.bucket),
		})
		return err
	}

	// Otherwise, put the updated configuration
	_, err = s.svc.PutBucketLifecycleConfiguration(&s3.PutBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
		LifecycleConfiguration: &s3.BucketLifecycleConfiguration{
			Rules: rules,
		},
	})

	return err
}

// GetPolicies returns all lifecycle policies by fetching S3 bucket lifecycle rules.
// The read ends with context.DeadlineExceeded when S3 gives no answer within a
// minute.
func (s *S3) GetPolicies() ([]common.LifecyclePolicy, error) {
	policies, _, err := s.lifecycleRules()
	return policies, err
}

func init() {
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		// An unexported method is found on a type that embeds *S3 too.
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

func (s *S3) ruleReader() providerrule.Reader[common.LifecyclePolicy] { return s.lifecycleRules }

func (s *S3) ruleSource() *providerrule.Source[common.LifecyclePolicy] {
	return &providerrule.Source[common.LifecyclePolicy]{Store: s, Read: s.lifecycleRulesContext}
}

// lifecycleRules is lifecycleRulesContext with a limit of its own.
func (s *S3) lifecycleRules() (policies []common.LifecyclePolicy, providerOnly []string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), providerrule.ReadLimit)
	defer cancel()
	return s.lifecycleRulesContext(ctx)
}

// lifecycleRulesContext returns what GetPolicies does, and the IDs of the
// enabled rules only S3 can apply: those a policy does not state in full, and
// those with no action a policy can name, which are not among the policies. The
// wait for the lock and the call of S3 end with ctx.
func (s *S3) lifecycleRulesContext(ctx context.Context) (policies []common.LifecyclePolicy, providerOnly []string, err error) {
	if err := policyrev.Poll(ctx, s.policiesMutex.TryRLock); err != nil {
		return nil, nil, err
	}
	defer s.policiesMutex.RUnlock()

	// Get lifecycle configuration from S3
	lifecycleConfig, err := s.svc.GetBucketLifecycleConfigurationWithContext(ctx, &s3.GetBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
	})

	if err != nil {
		// If no lifecycle configuration exists, return empty list
		if isNoSuchLifecycleConfiguration(err) {
			return []common.LifecyclePolicy{}, nil, nil
		}
		if ctx.Err() != nil {
			// The SDK's error does not wrap that of the context.
			return nil, nil, context.Cause(ctx)
		}
		return nil, nil, err
	}

	// Convert S3 lifecycle rules to common.LifecyclePolicy
	policies = make([]common.LifecyclePolicy, 0, len(lifecycleConfig.Rules))
	for _, rule := range lifecycleConfig.Rules {
		policy, whole, ok := rulePolicy(rule)
		if ok {
			if !whole {
				providerrule.Mark(&policy)
			}
			policies = append(policies, policy)
		}
		if !whole && aws.StringValue(rule.Status) == s3.ExpirationStatusEnabled {
			id := aws.StringValue(rule.ID)
			if id == "" {
				id = ruleWithoutID
			}
			providerOnly = append(providerOnly, id)
		}
	}

	return policies, providerOnly, nil
}

// ruleWithoutID stands for the ID of a rule that has none.
const ruleWithoutID = "(rule without an ID)"

// rulePolicy returns the lifecycle policy of a rule. ok is false for a rule
// that is not enabled, has no ID or has no action a policy can name. whole
// tells whether the policy states the rule in full, so that AddPolicy would
// write the same rule for it.
func rulePolicy(rule *s3.LifecycleRule) (policy common.LifecyclePolicy, whole, ok bool) {
	if rule.ID == nil || aws.StringValue(rule.Status) != s3.ExpirationStatusEnabled {
		return common.LifecyclePolicy{}, false, false
	}
	prefix, onlyPrefix := rulePrefix(rule)
	policy = common.LifecyclePolicy{ID: *rule.ID, Prefix: prefix}

	// rest loses each part the policy holds. What is left, such as a second
	// action or another storage class, is what the policy does not state.
	rest := *rule
	rest.ID, rest.Status, rest.Filter, rest.Prefix = nil, nil, nil, nil
	var days int64
	switch {
	case rule.Expiration != nil && rule.Expiration.Days != nil:
		policy.Action = actionDelete
		days = *rule.Expiration.Days
		expiration := *rule.Expiration
		expiration.Days = nil
		if !aws.BoolValue(expiration.ExpiredObjectDeleteMarker) {
			expiration.ExpiredObjectDeleteMarker = nil
		}
		if reflect.ValueOf(expiration).IsZero() {
			rest.Expiration = nil
		}
	case len(rule.Transitions) > 0 && rule.Transitions[0] != nil && rule.Transitions[0].Days != nil:
		policy.Action = actionArchive
		days = *rule.Transitions[0].Days
		transition := *rule.Transitions[0]
		transition.Days = nil
		if aws.StringValue(transition.StorageClass) == s3.TransitionStorageClassGlacier {
			transition.StorageClass = nil
		}
		if len(rule.Transitions) == 1 && reflect.ValueOf(transition).IsZero() {
			rest.Transitions = nil
		}
	default:
		return common.LifecyclePolicy{}, false, false
	}
	var err error
	policy.Retention, err = lifecycle.RetentionFromDays(days)
	return policy, err == nil && onlyPrefix && reflect.ValueOf(rest).IsZero(), true
}

// rulePrefix returns the prefix of a lifecycle rule and whether that prefix is
// the rule's whole filter. A filter without a field set is not: the SDK drops a
// filter element it does not know, and S3 states "every object" as an empty
// prefix.
func rulePrefix(rule *s3.LifecycleRule) (prefix string, whole bool) {
	if rule.Filter == nil {
		return aws.StringValue(rule.Prefix), rule.Prefix != nil
	}
	rest := *rule.Filter
	from := rest.Prefix
	rest.Prefix = nil
	if from == nil && rest.And != nil {
		and := *rest.And
		from = and.Prefix
		and.Prefix = nil
		if reflect.ValueOf(and).IsZero() {
			rest.And = nil
		}
	}
	whole = from != nil && rule.Prefix == nil && reflect.ValueOf(rest).IsZero()
	if from == nil {
		from = rule.Prefix
	}
	return aws.StringValue(from), whole
}

// isNoSuchLifecycleConfiguration checks if the error indicates no lifecycle configuration exists.
func isNoSuchLifecycleConfiguration(err error) bool {
	if err == nil {
		return false
	}
	// AWS SDK returns "NoSuchLifecycleConfiguration" as the error code or as a prefix.
	return strings.HasPrefix(err.Error(), "NoSuchLifecycleConfiguration")
}

// GetReplicationManager returns the replication manager for this backend.
// This method implements the common.ReplicationCapable interface.
func (s *S3) GetReplicationManager() (common.ReplicationManager, error) {
	if s.replicationManager == nil {
		return nil, common.ErrReplicationNotSupported
	}
	return s.replicationManager, nil
}

// SetReplicationManager allows manually setting a replication manager.
// This is useful for testing or when you want to share a replication manager
// across multiple backends.
func (s *S3) SetReplicationManager(rm common.ReplicationManager) {
	s.replicationManager = rm
}
