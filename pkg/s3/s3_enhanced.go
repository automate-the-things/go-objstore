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

package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/metamerge"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/encoding/httpbinding"
)

// PutWithContext stores an object in the backend with context support.
func (s *S3) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	return s.PutWithMetadata(ctx, key, data, nil)
}

// PutWithMetadata stores an object with associated metadata.
func (s *S3) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	input := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}

	// Add metadata if provided
	if metadata != nil {
		if metadata.ContentType != "" {
			input.ContentType = aws.String(metadata.ContentType)
		}
		if metadata.ContentEncoding != "" {
			input.ContentEncoding = aws.String(metadata.ContentEncoding)
		}
		if len(metadata.Custom) > 0 {
			input.Metadata = maps.Clone(metadata.Custom)
		}
	}

	return s.put(ctx, input, data, func(in *s3.PutObjectInput) error {
		_, err := s.svc.PutObject(ctx, in)
		return err
	})
}

// GetWithContext retrieves an object from the backend with context support.
// A missing key returns an error that wraps common.ErrKeyNotFound.
func (s *S3) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	result, err := s.svc.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, objectError(err, key)
	}
	return result.Body, nil
}

// GetMetadata retrieves only the metadata for an object. A missing key
// returns an error that wraps common.ErrKeyNotFound. A HEAD request cannot
// tell a missing bucket from a missing key, so a missing bucket reads as one.
func (s *S3) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	result, err := s.svc.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, objectError(err, key)
	}
	return metadataOf(result), nil
}

// metadataOf returns the metadata that a HEAD answer describes.
func metadataOf(result *s3.HeadObjectOutput) *common.Metadata {
	metadata := &common.Metadata{
		Size:         aws.ToInt64(result.ContentLength),
		LastModified: aws.ToTime(result.LastModified),
		ETag:         aws.ToString(result.ETag),
	}

	if result.ContentType != nil {
		metadata.ContentType = aws.ToString(result.ContentType)
	}
	if result.ContentEncoding != nil {
		metadata.ContentEncoding = aws.ToString(result.ContentEncoding)
	}

	// Convert S3 metadata to custom metadata. The SDK returns user metadata
	// keys in canonical header case (x-amz-meta-encryption_key_id comes back
	// as Encryption_key_id), and S3 stores them lowercased, so lowercasing
	// gives callers the names that were written.
	if len(result.Metadata) > 0 {
		metadata.Custom = make(map[string]string)
		for k, v := range result.Metadata {
			metadata.Custom[strings.ToLower(k)] = v
		}
	}

	return metadata
}

// UpdateMetadata updates the metadata for an existing object. A missing key
// returns an error that wraps common.ErrKeyNotFound, a missing bucket one that
// wraps common.ErrBucketNotFound. The object keeps its storage class and its
// encryption; encryption that cannot be repeated is refused with an error that
// wraps common.ErrNotSupported. It also keeps its legal hold, its retention and
// its event hold; when these cannot be read the update fails. It keeps the headers
// that common.Metadata has no field for, such as Cache-Control. The owner of the object keeps full
// control of it. An object whose ACL grants anything else is refused with an error
// that wraps common.ErrNotSupported, because the update could give back a grant
// that is revoked meanwhile. An object
// that another writer replaces in the meantime is kept, and the update returns
// ErrObjectChanged. An endpoint that does not name the ETag of the object cannot
// give that guarantee, and the update fails.
//
// The object is read again directly before the write, and a change of its legal
// hold, its retention or its headers also returns ErrObjectChanged. S3 has no
// condition on these: a change that keeps the ETag, made between that read and
// the end of the write, is not detected and is lost.
func (s *S3) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	return s.updateMetadata(ctx, key, func(*common.Metadata) *common.Metadata { return metadata })
}

func init() {
	metamerge.Register(func(s *S3) metamerge.Update[common.Metadata] { return s.mergeMetadata })
}

// mergeMetadata is UpdateMetadata with the metadata that merge returns for the
// stored one. The encrypted storage uses it, see package metamerge.
func (s *S3) mergeMetadata(ctx context.Context, key string, merge func(stored *common.Metadata) *common.Metadata) error {
	return s.updateMetadata(ctx, key, merge)
}

// updateMetadata copies the object onto itself with the metadata that merge
// returns for the stored one. One client and one bucket serve the whole update,
// from the first read to the last write, and all of it is for the object of that
// read. A key that common.ValidateKey refuses sends no request.
func (s *S3) updateMetadata(ctx context.Context, key string, merge func(stored *common.Metadata) *common.Metadata) error {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	input := &s3.CopyObjectInput{
		Bucket: aws.String(s.bucket),
		// S3 URL-decodes the copy source, so it is sent escaped.
		CopySource:        aws.String(httpbinding.EscapePath(s.bucket+"/"+key, false)),
		Key:               aws.String(key),
		MetadataDirective: types.MetadataDirectiveReplace,
	}

	// S3 gives a copy the STANDARD class unless the request names one, so a
	// self-copy must carry the class the object already has.
	head, err := s.svc.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return s.missingObjectError(ctx, objectError(err, key))
	}
	if aws.ToString(head.ETag) == "" {
		return fmt.Errorf("%w: %s", errNoSourceETag, key)
	}
	input.StorageClass = head.StorageClass

	if metadata := merge(metadataOf(head)); metadata != nil {
		if metadata.ContentType != "" {
			input.ContentType = aws.String(metadata.ContentType)
		}
		if metadata.ContentEncoding != "" {
			input.ContentEncoding = aws.String(metadata.ContentEncoding)
		}
		if len(metadata.Custom) > 0 {
			input.Metadata = maps.Clone(metadata.Custom)
		}
	}

	if err := copyHeaders(input, head); err != nil {
		return err
	}
	// CopyObject takes sources up to 5 GiB; Put stores larger seekable
	// bodies as multipart uploads, so those are copied part by part.
	if aws.ToInt64(head.ContentLength) > maxCopyObjectSize {
		return s.copyMultipart(ctx, input, head)
	}
	if err := copyEncryption(input, head); err != nil {
		return err
	}
	// The copy is a new version, which has only the protection that the
	// request names.
	start := time.Now()
	lock, err := s.objectLock(ctx, input.Bucket, input.Key, head, start)
	if err != nil {
		return err
	}
	input.ObjectLockMode, input.ObjectLockRetainUntilDate, input.ObjectLockLegalHoldStatus = lock.mode, lock.until, lock.hold
	input.ObjectLockEventHold, input.ObjectLockEventHoldDurationDays, input.ObjectLockEventHoldDurationYears = lock.event, lock.days, lock.years
	was := sourceState{head: head, lock: lock, start: start}
	grant, err := s.ownerGrant(ctx, input.Bucket, input.Key)
	if err != nil {
		return err
	}
	// The metadata, the class, the encryption and the lock belong to the object
	// that head describes. The first condition refuses another source, the second
	// a write that lands after S3 has selected the source.
	input.CopySourceIfMatch, input.IfMatch = head.ETag, head.ETag

	return withOwnerGrant(grant, func(grant *string) error {
		// A hold, a retention or a header can change while the ETag stays, so no
		// condition detects it. Nothing may come between this check and the copy:
		// S3 does not guard the time that remains.
		if err := s.sameVersion(ctx, input, was); err != nil {
			return err
		}
		input.GrantFullControl = grant
		_, err := s.svc.CopyObject(ctx, input)
		return changedError(objectError(err, key))
	})
}

// copyHeaders sets on in the headers of the object that common.Metadata has no
// field for. S3 drops what a copy that replaces the metadata does not name. An
// Expires value that is not a date cannot be repeated and is an error that wraps
// common.ErrNotSupported.
func copyHeaders(in *s3.CopyObjectInput, head *s3.HeadObjectOutput) error {
	if head.Expires == nil && aws.ToString(head.ExpiresString) != "" {
		return fmt.Errorf("%w: the Expires header of %s is not a date, and a copy cannot keep it", common.ErrNotSupported, aws.ToString(in.Key))
	}
	in.CacheControl, in.ContentDisposition, in.ContentLanguage = head.CacheControl, head.ContentDisposition, head.ContentLanguage
	in.Expires, in.WebsiteRedirectLocation = head.Expires, head.WebsiteRedirectLocation
	return nil
}

// copyEncryption sets on in the server-side encryption that head reports for the
// object: algorithm, KMS key and bucket key. A copy that leaves them out gets the
// default of the bucket, which may be another key. Encryption that the copy
// cannot repeat is an error that wraps common.ErrNotSupported. S3 does not report
// a KMS encryption context, so a context of the caller's own is not kept.
func copyEncryption(in *s3.CopyObjectInput, head *s3.HeadObjectOutput) error {
	sse, err := encryptionOf(head, aws.ToString(in.Key), "copy")
	if err != nil {
		return err
	}
	in.ServerSideEncryption, in.SSEKMSKeyId, in.BucketKeyEnabled = sse.algorithm, sse.kmsKeyID, sse.bucketKey
	return nil
}

// missingObjectError tells a missing bucket from a missing key, which the 404
// of a HEAD request on an object does not. When err is common.ErrKeyNotFound it
// looks the bucket up and returns err only if the bucket exists. A missing bucket
// is an error that wraps common.ErrBucketNotFound, and a lookup that fails in
// another way is returned wrapped, as neither of the two.
func (s *S3) missingObjectError(ctx context.Context, err error) error {
	if !errors.Is(err, common.ErrKeyNotFound) {
		return err
	}
	_, berr := s.svc.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)})
	switch {
	case berr == nil:
		return err
	case awsCode(berr) == codeNoSuchBucket, isObjectNotFound(berr):
		return fmt.Errorf("%w: %s: %w", common.ErrBucketNotFound, s.bucket, berr)
	}
	return fmt.Errorf("s3: look up bucket %s: %w", s.bucket, berr)
}

// DeleteWithContext removes an object from the backend with context support.
func (s *S3) DeleteWithContext(ctx context.Context, key string) error {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	_, err := s.svc.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	return err
}

// Exists checks if an object exists in the backend. A missing key gives
// false and a nil error; any other failure is returned. A HEAD request cannot
// tell a missing bucket from a missing key, so a missing bucket also gives false.
func (s *S3) Exists(ctx context.Context, key string) (bool, error) {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return false, err
	}
	_, err := s.svc.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isObjectNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ListWithContext returns a list of keys with context support.
func (s *S3) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	s = s.snapshot()
	var keys []string
	var continuationToken *string

	for {
		input := &s3.ListObjectsV2Input{
			Bucket: aws.String(s.bucket),
			Prefix: aws.String(prefix),
		}

		if continuationToken != nil {
			input.ContinuationToken = continuationToken
		}

		result, err := s.svc.ListObjectsV2(ctx, input)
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

// ListWithOptions returns a paginated list of objects with full metadata.
func (s *S3) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	s = s.snapshot()
	if opts == nil {
		opts = &common.ListOptions{}
	}

	input := &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
	}

	if opts.Prefix != "" {
		input.Prefix = aws.String(opts.Prefix)
	}
	if opts.Delimiter != "" {
		input.Delimiter = aws.String(opts.Delimiter)
	}
	if opts.MaxResults > 0 {
		input.MaxKeys = aws.Int32(int32(min(opts.MaxResults, math.MaxInt32))) //nolint:gosec // clamped to the int32 range
	}
	if opts.ContinueFrom != "" {
		input.ContinuationToken = aws.String(opts.ContinueFrom)
	}

	result, err := s.svc.ListObjectsV2(ctx, input)
	if err != nil {
		return nil, err
	}

	listResult := &common.ListResult{
		Objects:        make([]*common.ObjectInfo, 0, len(result.Contents)),
		CommonPrefixes: make([]string, 0, len(result.CommonPrefixes)),
		Truncated:      aws.ToBool(result.IsTruncated),
	}

	// Convert S3 objects to ObjectInfo
	for _, obj := range result.Contents {
		if obj.Key == nil {
			continue
		}

		metadata := &common.Metadata{
			Size: aws.ToInt64(obj.Size),
			ETag: aws.ToString(obj.ETag),
		}
		if obj.LastModified != nil {
			metadata.LastModified = *obj.LastModified
		} else {
			metadata.LastModified = time.Now()
		}

		objInfo := &common.ObjectInfo{
			Key:      *obj.Key,
			Metadata: metadata,
		}
		listResult.Objects = append(listResult.Objects, objInfo)
	}

	// Convert common prefixes
	for _, prefix := range result.CommonPrefixes {
		if prefix.Prefix != nil {
			listResult.CommonPrefixes = append(listResult.CommonPrefixes, *prefix.Prefix)
		}
	}

	// Set next token
	if result.NextContinuationToken != nil {
		listResult.NextToken = *result.NextContinuationToken
	}

	return listResult, nil
}
