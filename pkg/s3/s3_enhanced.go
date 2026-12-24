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
	"net/http"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"        //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/service/s3" //nolint:staticcheck // Using v1 SDK, migration to v2 planned
)

// PutWithContext stores an object in the backend with context support.
func (s *S3) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	return s.PutWithMetadata(ctx, key, data, nil)
}

// PutWithMetadata stores an object with associated metadata.
func (s *S3) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	input := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
		Body:   aws.ReadSeekCloser(data),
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
			input.Metadata = make(map[string]*string)
			for k, v := range metadata.Custom {
				input.Metadata[k] = aws.String(v)
			}
		}
	}

	_, err := s.svc.PutObjectWithContext(ctx, input)
	return err
}

// GetWithContext retrieves an object from the backend with context support.
// A missing key returns an error that wraps common.ErrKeyNotFound.
func (s *S3) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	result, err := s.svc.GetObjectWithContext(ctx, &s3.GetObjectInput{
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
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	result, err := s.svc.HeadObjectWithContext(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, objectError(err, key)
	}

	metadata := &common.Metadata{
		Size:         aws.Int64Value(result.ContentLength),
		LastModified: aws.TimeValue(result.LastModified),
		ETag:         aws.StringValue(result.ETag),
	}

	if result.ContentType != nil {
		metadata.ContentType = aws.StringValue(result.ContentType)
	}
	if result.ContentEncoding != nil {
		metadata.ContentEncoding = aws.StringValue(result.ContentEncoding)
	}

	// Convert S3 metadata to custom metadata. The SDK returns user metadata
	// keys in canonical header case (x-amz-meta-encryption_key_id comes back
	// as Encryption_key_id), and S3 stores them lowercased, so lowercasing
	// gives callers the names that were written.
	if len(result.Metadata) > 0 {
		metadata.Custom = make(map[string]string)
		for k, v := range result.Metadata {
			if v != nil {
				metadata.Custom[strings.ToLower(k)] = *v
			}
		}
	}

	return metadata, nil
}

// UpdateMetadata updates the metadata for an existing object. A missing key
// returns an error that wraps common.ErrKeyNotFound.
func (s *S3) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	input := &s3.CopyObjectInput{
		Bucket:            aws.String(s.bucket),
		CopySource:        aws.String(s.bucket + "/" + key),
		Key:               aws.String(key),
		MetadataDirective: aws.String("REPLACE"),
	}

	if metadata != nil {
		if metadata.ContentType != "" {
			input.ContentType = aws.String(metadata.ContentType)
		}
		if metadata.ContentEncoding != "" {
			input.ContentEncoding = aws.String(metadata.ContentEncoding)
		}
		if len(metadata.Custom) > 0 {
			input.Metadata = make(map[string]*string)
			for k, v := range metadata.Custom {
				input.Metadata[k] = aws.String(v)
			}
		}
	}

	_, err := s.svc.CopyObjectWithContext(ctx, input)
	return objectError(err, key)
}

// DeleteWithContext removes an object from the backend with context support.
func (s *S3) DeleteWithContext(ctx context.Context, key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	_, err := s.svc.DeleteObjectWithContext(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	return err
}

// DeleteIfMatch deletes key only if its ETag is still etag, the value a listing
// or GetMetadata reported, quotes included. The service checks and deletes in
// one step (If-Match). An object replaced since returns an error that wraps
// common.ErrObjectChanged, a missing one common.ErrKeyNotFound, and an empty
// etag is refused with common.ErrInvalidArgument.
func (s *S3) DeleteIfMatch(ctx context.Context, key, etag string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if etag == "" {
		return fmt.Errorf("%w: no ETag to delete %s by", common.ErrInvalidArgument, key)
	}
	// This SDK version has no IfMatch field on DeleteObjectInput. The header
	// is set before Send, which signs it.
	req, _ := s.svc.DeleteObjectRequest(&s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	req.SetContext(ctx)
	req.HTTPRequest.Header.Set("If-Match", etag)
	err := req.Send()
	var answer interface{ StatusCode() int }
	if errors.As(err, &answer) &&
		(answer.StatusCode() == http.StatusPreconditionFailed || answer.StatusCode() == http.StatusConflict) {
		return fmt.Errorf("%w: %s: %w", common.ErrObjectChanged, key, err)
	}
	return objectError(err, key)
}

// Exists checks if an object exists in the backend. A missing key gives
// false and a nil error; any other failure is returned. A HEAD request cannot
// tell a missing bucket from a missing key, so a missing bucket also gives false.
func (s *S3) Exists(ctx context.Context, key string) (bool, error) {
	if err := common.ValidateKey(key); err != nil {
		return false, err
	}
	_, err := s.svc.HeadObjectWithContext(ctx, &s3.HeadObjectInput{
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

		result, err := s.svc.ListObjectsV2WithContext(ctx, input)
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

// ListWithOptions returns a paginated list of objects with full metadata.
func (s *S3) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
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
		input.MaxKeys = aws.Int64(int64(opts.MaxResults))
	}
	if opts.ContinueFrom != "" {
		input.ContinuationToken = aws.String(opts.ContinueFrom)
	}

	result, err := s.svc.ListObjectsV2WithContext(ctx, input)
	if err != nil {
		return nil, err
	}

	listResult := &common.ListResult{
		Objects:        make([]*common.ObjectInfo, 0, len(result.Contents)),
		CommonPrefixes: make([]string, 0, len(result.CommonPrefixes)),
		Truncated:      aws.BoolValue(result.IsTruncated),
	}

	// Convert S3 objects to ObjectInfo
	for _, obj := range result.Contents {
		if obj.Key == nil {
			continue
		}

		metadata := &common.Metadata{
			Size: aws.Int64Value(obj.Size),
			ETag: aws.StringValue(obj.ETag),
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
