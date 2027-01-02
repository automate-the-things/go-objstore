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
	"io"
	"math"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Constants
const (
	// settingStorageClass is the S3 storage class objects are written with.
	settingStorageClass = "storage_class"
	// settingTransitionStorageClass is the class an "archive" lifecycle
	// policy transitions objects to (default GLACIER).
	settingTransitionStorageClass = "transition_storage_class"
	actionDelete                  = "delete"
	actionArchive                 = "archive"
)

// s3API is the part of the aws-sdk-go-v2 S3 client this backend calls;
// *s3.Client implements it, and the tests put fakes in its place.
type s3API interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, in *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	CopyObject(ctx context.Context, in *s3.CopyObjectInput, optFns ...func(*s3.Options)) (*s3.CopyObjectOutput, error)
	GetObjectTagging(ctx context.Context, in *s3.GetObjectTaggingInput, optFns ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error)
	ListObjectAnnotations(ctx context.Context, in *s3.ListObjectAnnotationsInput, optFns ...func(*s3.Options)) (*s3.ListObjectAnnotationsOutput, error)
	GetObjectRetention(ctx context.Context, in *s3.GetObjectRetentionInput, optFns ...func(*s3.Options)) (*s3.GetObjectRetentionOutput, error)
	GetObjectLegalHold(ctx context.Context, in *s3.GetObjectLegalHoldInput, optFns ...func(*s3.Options)) (*s3.GetObjectLegalHoldOutput, error)
	DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, optFns ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)

	GetBucketLifecycleConfiguration(ctx context.Context, in *s3.GetBucketLifecycleConfigurationInput, optFns ...func(*s3.Options)) (*s3.GetBucketLifecycleConfigurationOutput, error)
	PutBucketLifecycleConfiguration(ctx context.Context, in *s3.PutBucketLifecycleConfigurationInput, optFns ...func(*s3.Options)) (*s3.PutBucketLifecycleConfigurationOutput, error)
	DeleteBucketLifecycle(ctx context.Context, in *s3.DeleteBucketLifecycleInput, optFns ...func(*s3.Options)) (*s3.DeleteBucketLifecycleOutput, error)

	CreateMultipartUpload(ctx context.Context, in *s3.CreateMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	UploadPart(ctx context.Context, in *s3.UploadPartInput, optFns ...func(*s3.Options)) (*s3.UploadPartOutput, error)
	UploadPartCopy(ctx context.Context, in *s3.UploadPartCopyInput, optFns ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error)
	CompleteMultipartUpload(ctx context.Context, in *s3.CompleteMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(ctx context.Context, in *s3.AbortMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
	ListMultipartUploads(ctx context.Context, in *s3.ListMultipartUploadsInput, optFns ...func(*s3.Options)) (*s3.ListMultipartUploadsOutput, error)

	CreateBucket(ctx context.Context, in *s3.CreateBucketInput, optFns ...func(*s3.Options)) (*s3.CreateBucketOutput, error)
	DeleteBucket(ctx context.Context, in *s3.DeleteBucketInput, optFns ...func(*s3.Options)) (*s3.DeleteBucketOutput, error)
	HeadBucket(ctx context.Context, in *s3.HeadBucketInput, optFns ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
	ListBuckets(ctx context.Context, in *s3.ListBucketsInput, optFns ...func(*s3.Options)) (*s3.ListBucketsOutput, error)
}

var _ s3API = (*s3.Client)(nil)

// S3 is a storage backend that stores files in Amazon S3. Configure can run next
// to other calls: each operation takes the configuration once, with snapshot, and
// keeps it to its end, cleanup included.
type S3 struct {
	mu                 sync.RWMutex // guards the fields that Configure and SetReplicationManager set
	svc                s3API
	bucket             string
	region             string
	multipartExpiry    time.Duration // zero means multipart.DefaultExpiry
	storageClass       string        // StorageClass on PutObject and multipart create; empty leaves the bucket default
	transitionClass    string        // lifecycle "archive" target; empty means GLACIER
	multipartThreshold int64         // Put above this size goes multipart; zero means defaultMultipartThreshold
	partSize           int64         // smallest part of an automatic multipart Put; zero means defaultPartSize
	abortTimeout       time.Duration // bound on the cleanup abort of a failed automatic multipart Put; zero means defaultAbortTimeout
	policiesMutex      sync.RWMutex
	replicationManager common.ReplicationManager
}

// New creates a new S3 storage backend.
func New() common.Storage {
	return &S3{}
}

// snapshot returns an S3 with the configuration of this moment, which a later
// Configure does not change. It has locks of its own and no replication manager.
func (s *S3) snapshot() *S3 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return &S3{
		svc:                s.svc,
		bucket:             s.bucket,
		region:             s.region,
		multipartExpiry:    s.multipartExpiry,
		storageClass:       s.storageClass,
		transitionClass:    s.transitionClass,
		multipartThreshold: s.multipartThreshold,
		partSize:           s.partSize,
		abortTimeout:       s.abortTimeout,
	}
}

// Configure sets up the backend with the necessary settings. The access key
// and secret key come from creds, never from settings; with a zero creds the
// SDK's default credential chain applies. After an error the backend is as it
// was before the call. An operation that is running keeps the configuration it
// started with. The parts, the completion and the abort of an upload started with
// InitiateMultipartUpload are operations of their own, and use the configuration
// of their time.
func (s *S3) Configure(settings map[string]string, creds common.Credentials) error {
	if err := common.RejectCredentialSettings(settings); err != nil {
		return err
	}
	bucket := settings["bucket"]
	if bucket == "" {
		return common.ErrBucketNotSet
	}
	return s.configureClient(bucket, settings, creds)
}

// NewManager returns an S3 that manages buckets and has no bucket of its own,
// so the bucket setting is not required. Bucket returns the Storage of a
// bucket that reuses the manager's client and credentials.
func NewManager(settings map[string]string, creds common.Credentials) (*S3, error) {
	if err := common.RejectCredentialSettings(settings); err != nil {
		return nil, err
	}
	s := &S3{}
	if err := s.configureClient("", settings, creds); err != nil {
		return nil, err
	}
	return s, nil
}

// configureClient builds the client from the region and endpoint settings and
// the credential handles, and reads the multipartExpiry setting. The handles
// are opened only to build the SDK credential and are not retained. The client,
// bucket and settings are set together, after the last step that can fail.
func (s *S3) configureClient(bucket string, settings map[string]string, creds common.Credentials) error {
	expiry, err := multipart.ParseExpiry(settings)
	if err != nil {
		return err
	}
	storageClass, transitionClass, err := parseStorageClasses(settings)
	if err != nil {
		return err
	}

	// No credential handles leaves the SDK default chain (environment,
	// shared files, instance role) to find credentials, as the v1 session did.
	opts := []func(*config.LoadOptions) error{config.WithRegion(settings["region"])}
	if !creds.IsZero() {
		if creds.Key == nil {
			return common.ErrAccessKeyNotSet
		}
		if creds.Secret == nil {
			return common.ErrSecretKeyNotSet
		}
		err := creds.Open(func(key, secret []byte) error {
			opts = append(opts, config.WithCredentialsProvider(
				credentials.NewStaticCredentialsProvider(string(key), string(secret), "")))
			return nil
		})
		if err != nil {
			return err
		}
	}
	cfg, err := config.LoadDefaultConfig(context.Background(), opts...)
	if err != nil {
		return err
	}

	endpoint, pathStyle := settings["endpoint"], settings["forcePathStyle"] == "true"
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		// BaseEndpoint also holds an endpoint of the SDK configuration, such
		// as AWS_ENDPOINT_URL_S3. The default endpoints of AWS keep the bucket
		// in the host name.
		if aws.ToString(o.BaseEndpoint) != "" {
			o.UsePathStyle = pathStyle
		}
		// Amazon S3 keeps the SDK default, a CRC on every write: a bucket with an
		// Object Lock retention refuses a PutObject without one. Other
		// S3-compatible endpoints do not all accept the default CRC32
		// trailers, so they get checksums only where the API requires them,
		// unless the SDK configuration asks for the checksums by name.
		// The parts of an automatic multipart upload follow the same setting.
		if !isAWSEndpoint(aws.ToString(o.BaseEndpoint)) && !asksForChecksums(cfg) {
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		}
		// The check of a response stays as the SDK configuration has it. An
		// object without a checksum is no reason for a log line on each read.
		o.DisableLogOutputChecksumValidationSkipped = true
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.svc = client
	s.bucket = bucket
	s.region = settings["region"]
	s.multipartExpiry = expiry
	s.storageClass = storageClass
	s.transitionClass = transitionClass
	return nil
}

// asksForChecksums reports whether the environment or the shared configuration
// file sets the checksum calculation to when_supported. The SDK uses that value
// as its default too, so the value in cfg alone does not tell.
func asksForChecksums(cfg aws.Config) bool {
	const supported = aws.RequestChecksumCalculationWhenSupported
	if cfg.RequestChecksumCalculation != supported {
		return false
	}
	for _, source := range cfg.ConfigSources {
		switch c := source.(type) {
		case config.EnvConfig:
			if c.RequestChecksumCalculation == supported {
				return true
			}
		case config.SharedConfig:
			if c.RequestChecksumCalculation == supported {
				return true
			}
		}
	}
	return false
}

// directoryBucketName matches the name of a directory bucket, such as
// base--use1-az4--x-s3, or of an access point of one. The middle part is the ID of
// an Availability Zone or a Local Zone.
var directoryBucketName = regexp.MustCompile(`.--[a-z0-9]+(-[a-z0-9]+)*-az[0-9]+--xa?-s3$`)

// isDirectoryBucket reports whether bucket names a directory bucket or an access
// point of one. A name with only the ending is not enough: a compatible store can
// have such a bucket, and what a directory bucket does not support, such as an ACL,
// must be read there.
func isDirectoryBucket(bucket string) bool {
	return directoryBucketName.MatchString(bucket)
}

// awsRegionLabel matches a region in a host name, such as us-gov-west-1.
var awsRegionLabel = regexp.MustCompile(`^[a-z]+(-[a-z]+)+-[0-9]+$`)

// isAWSEndpoint reports whether the endpoint of a client is Amazon S3 itself: it
// is empty, or its host is a name of the S3 service. Other amazonaws.com names,
// such as a load balancer or the public name of an EC2 instance, can be a
// compatible store of the user.
//
// The labels before the domain are, from the right: "vpce" for an interface
// endpoint, the region, "dualstack", and the service. Only the service is always
// there. What comes before it, a bucket or an access point, does not count.
func isAWSEndpoint(endpoint string) bool {
	if endpoint == "" {
		return true
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	// One final dot marks a complete DNS name and is the same host.
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	name, ok := strings.CutSuffix(host, ".amazonaws.com")
	if !ok {
		if name, ok = strings.CutSuffix(host, ".amazonaws.com.cn"); !ok {
			return false
		}
	}
	labels := strings.Split(name, ".")
	last := func() string { return labels[len(labels)-1] }
	drop := func(match bool) {
		if match && len(labels) > 1 {
			labels = labels[:len(labels)-1]
		}
	}
	drop(last() == "vpce")
	drop(awsRegionLabel.MatchString(last()))
	drop(last() == "dualstack")
	// "s3-" starts the names of the FIPS, accelerate and access point endpoints
	// and the old form s3-us-west-2; "s3express-" those of directory buckets.
	return last() == "s3" || strings.HasPrefix(last(), "s3-") || strings.HasPrefix(last(), "s3express-")
}

// Put stores an object in the backend.
func (s *S3) Put(key string, data io.Reader) error {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	input := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}
	return s.put(context.Background(), input, data, func(in *s3.PutObjectInput) error {
		_, err := s.svc.PutObject(context.Background(), in)
		return err
	})
}

// put sends input with data as its body through send, setting the configured
// storage class. A seekable body larger than the multipart threshold goes
// through an automatic multipart upload instead, since a single PutObject
// cannot carry more than 5 GiB. A body whose length cannot be measured goes
// through putStream.
func (s *S3) put(ctx context.Context, input *s3.PutObjectInput, data io.Reader, send func(*s3.PutObjectInput) error) error {
	if s.storageClass != "" {
		input.StorageClass = types.StorageClass(s.storageClass)
	}
	if rs, ok := data.(io.ReadSeeker); ok {
		start, end, ok, err := seekExtent(rs)
		if err != nil {
			return err
		}
		if ok && end-start > s.threshold() {
			return s.putMultipart(ctx, input, rs, start, end-start)
		}
		if ok {
			input.Body = data
			return send(input)
		}
	}
	if data == nil {
		return send(input)
	}
	return s.putStream(ctx, input, data, s.streamSchedule(), send)
}

// parseStorageClasses reads the storage_class and transition_storage_class
// settings. Either may be empty; a value S3 does not know is a
// *StorageClassError. Values are matched without regard to case.
func parseStorageClasses(settings map[string]string) (storageClass, transitionClass string, err error) {
	storageClass, err = storageClassSetting(settings, settingStorageClass, classNames(types.StorageClass("").Values()))
	if err != nil {
		return "", "", err
	}
	transitionClass, err = storageClassSetting(settings, settingTransitionStorageClass, classNames(types.TransitionStorageClass("").Values()))
	if err != nil {
		return "", "", err
	}
	return storageClass, transitionClass, nil
}

// classNames turns the SDK's enum values into the strings a setting names.
func classNames[T ~string](values []T) []string {
	names := make([]string, len(values))
	for i, v := range values {
		names[i] = string(v)
	}
	return names
}

func storageClassSetting(settings map[string]string, name string, known []string) (string, error) {
	v := strings.TrimSpace(settings[name])
	if v == "" {
		return "", nil
	}
	for _, k := range known {
		if strings.EqualFold(v, k) {
			return k, nil
		}
	}
	return "", &StorageClassError{Setting: name, Class: settings[name]}
}

// transitionStorageClass is the class an "archive" lifecycle policy moves
// objects to: the transition_storage_class setting, GLACIER by default.
func (s *S3) transitionStorageClass() string {
	if s.transitionClass != "" {
		return s.transitionClass
	}
	return string(types.TransitionStorageClassGlacier)
}

// Get retrieves an object from the backend. A missing key returns an error
// that wraps common.ErrKeyNotFound.
func (s *S3) Get(key string) (io.ReadCloser, error) {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	result, err := s.svc.GetObject(context.Background(), &s3.GetObjectInput{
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
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	_, err := s.svc.DeleteObject(context.Background(), &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	return err
}

// List returns a list of keys that start with the given prefix.
func (s *S3) List(prefix string) ([]string, error) {
	s = s.snapshot()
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

		result, err := s.svc.ListObjectsV2(context.Background(), input)
		if err != nil {
			return nil, err
		}

		for _, obj := range result.Contents {
			if obj.Key != nil {
				keys = append(keys, *obj.Key)
			}
		}

		if !aws.ToBool(result.IsTruncated) {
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
	if policy.ID == "" {
		return common.ErrInvalidPolicy
	}
	if policy.Action != actionDelete && policy.Action != actionArchive {
		return common.ErrInvalidPolicy
	}

	s.policiesMutex.Lock()
	defer s.policiesMutex.Unlock()
	s = s.snapshot()

	// Get existing lifecycle configuration
	existingConfig, err := s.svc.GetBucketLifecycleConfiguration(context.Background(), &s3.GetBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
	})

	var rules []types.LifecycleRule
	if err != nil {
		// If no lifecycle configuration exists, start with empty rules
		if !isNoSuchLifecycleConfiguration(err) {
			return err
		}
		rules = []types.LifecycleRule{}
	} else {
		// Remove existing rule with same ID if it exists
		for _, rule := range existingConfig.Rules {
			if rule.ID != nil && *rule.ID != policy.ID {
				rules = append(rules, rule)
			}
		}
	}

	// Convert retention duration to days (minimum 1 day)
	days := int32(max(1, min(policy.Retention.Hours()/24, math.MaxInt32)))

	// Create new lifecycle rule based on action
	rule := types.LifecycleRule{
		ID:     aws.String(policy.ID),
		Status: types.ExpirationStatusEnabled,
		Filter: &types.LifecycleRuleFilter{
			Prefix: aws.String(policy.Prefix),
		},
	}

	if policy.Action == "delete" {
		rule.Expiration = &types.LifecycleExpiration{
			Days: aws.Int32(days),
		}
	} else if policy.Action == "archive" {
		rule.Transitions = []types.Transition{
			{
				Days:         aws.Int32(days),
				StorageClass: types.TransitionStorageClass(s.transitionStorageClass()),
			},
		}
	}

	rules = append(rules, rule)

	// Put the updated lifecycle configuration
	_, err = s.svc.PutBucketLifecycleConfiguration(context.Background(), &s3.PutBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{
			Rules: rules,
		},
	})

	return err
}

// RemovePolicy removes a lifecycle policy by updating S3 bucket lifecycle rules.
func (s *S3) RemovePolicy(id string) error {
	s.policiesMutex.Lock()
	defer s.policiesMutex.Unlock()
	s = s.snapshot()

	// Get existing lifecycle configuration
	existingConfig, err := s.svc.GetBucketLifecycleConfiguration(context.Background(), &s3.GetBucketLifecycleConfigurationInput{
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
	var rules []types.LifecycleRule
	for _, rule := range existingConfig.Rules {
		if rule.ID != nil && *rule.ID != id {
			rules = append(rules, rule)
		}
	}

	// If no rules left, delete the lifecycle configuration entirely
	if len(rules) == 0 {
		_, err = s.svc.DeleteBucketLifecycle(context.Background(), &s3.DeleteBucketLifecycleInput{
			Bucket: aws.String(s.bucket),
		})
		return err
	}

	// Otherwise, put the updated configuration
	_, err = s.svc.PutBucketLifecycleConfiguration(context.Background(), &s3.PutBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{
			Rules: rules,
		},
	})

	return err
}

// GetPolicies returns all lifecycle policies by fetching S3 bucket lifecycle rules.
func (s *S3) GetPolicies() ([]common.LifecyclePolicy, error) {
	s.policiesMutex.RLock()
	defer s.policiesMutex.RUnlock()
	s = s.snapshot()

	// Get lifecycle configuration from S3
	lifecycleConfig, err := s.svc.GetBucketLifecycleConfiguration(context.Background(), &s3.GetBucketLifecycleConfigurationInput{
		Bucket: aws.String(s.bucket),
	})

	if err != nil {
		// If no lifecycle configuration exists, return empty list
		if isNoSuchLifecycleConfiguration(err) {
			return []common.LifecyclePolicy{}, nil
		}
		return nil, err
	}

	// Convert S3 lifecycle rules to common.LifecyclePolicy
	policies := make([]common.LifecyclePolicy, 0, len(lifecycleConfig.Rules))
	for _, rule := range lifecycleConfig.Rules {
		if rule.ID == nil || rule.Status != types.ExpirationStatusEnabled {
			continue
		}

		policy := common.LifecyclePolicy{
			ID: *rule.ID,
		}

		// Extract prefix from filter
		if rule.Filter != nil && rule.Filter.Prefix != nil {
			policy.Prefix = *rule.Filter.Prefix
		}

		// Determine action and retention based on rule configuration
		if rule.Expiration != nil && rule.Expiration.Days != nil {
			policy.Action = "delete"
			policy.Retention = time.Duration(*rule.Expiration.Days) * 24 * time.Hour
		} else if len(rule.Transitions) > 0 && rule.Transitions[0].Days != nil {
			// Use the first transition for archive action
			policy.Action = "archive"
			policy.Retention = time.Duration(*rule.Transitions[0].Days) * 24 * time.Hour
		} else {
			// Skip rules we don't understand
			continue
		}

		policies = append(policies, policy)
	}

	return policies, nil
}

// isNoSuchLifecycleConfiguration checks if the error indicates no lifecycle configuration exists.
func isNoSuchLifecycleConfiguration(err error) bool {
	if err == nil {
		return false
	}
	if awsCode(err) == codeNoSuchLifecycle {
		return true
	}
	// A plain error that names the code, as a proxy or a test double returns it.
	return strings.HasPrefix(err.Error(), codeNoSuchLifecycle)
}

// GetReplicationManager returns the replication manager for this backend.
// This method implements the common.ReplicationCapable interface.
func (s *S3) GetReplicationManager() (common.ReplicationManager, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.replicationManager == nil {
		return nil, common.ErrReplicationNotSupported
	}
	return s.replicationManager, nil
}

// SetReplicationManager allows manually setting a replication manager.
// This is useful for testing or when you want to share a replication manager
// across multiple backends.
func (s *S3) SetReplicationManager(rm common.ReplicationManager) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replicationManager = rm
}
