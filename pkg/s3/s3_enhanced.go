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
	"crypto/fips140"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"         //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/aws/awserr"  //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/aws/request" //nolint:staticcheck // Using v1 SDK, migration to v2 planned
	"github.com/aws/aws-sdk-go/service/s3"  //nolint:staticcheck // Using v1 SDK, migration to v2 planned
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
	_, err := s.svc.PutObjectWithContext(ctx, s.putObjectInput(key, data, metadata))
	return err
}

// putObjectInput builds the request of a put: the object, its content type and
// encoding, and its custom metadata. metadata may be nil.
func (s *S3) putObjectInput(key string, data io.Reader, metadata *common.Metadata) *s3.PutObjectInput {
	input := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
		Body:   aws.ReadSeekCloser(data),
	}
	if metadata == nil {
		return input
	}
	if metadata.ContentType != "" {
		input.ContentType = aws.String(metadata.ContentType)
	}
	if metadata.ContentEncoding != "" {
		input.ContentEncoding = aws.String(metadata.ContentEncoding)
	}
	if len(metadata.Custom) > 0 {
		input.Metadata = make(map[string]*string, len(metadata.Custom))
		for k, v := range metadata.Custom {
			input.Metadata[k] = aws.String(v)
		}
	}
	return input
}

// maxPutSize is the largest object one PutObject takes.
const maxPutSize = common.MaxPartSize

// PutIfAbsent stores an object only if its key has none, as
// common.ConditionalPutter describes it. It is one PutObject request with the
// signed header If-None-Match: *, so the service decides.
//
// With a custom endpoint it returns an error that wraps common.ErrNotSupported,
// without reading data or sending a request, unless ConditionalPutSetting is
// "true". A conflict with another request for the key returns an error that
// wraps common.ErrUnavailable: the key may still be free, and the caller may
// try again.
//
// A body that cannot be rewound is first copied to a temporary file in
// os.TempDir, which is removed before the call returns. A body larger than one
// PutObject takes, 5 GiB, is refused with an error that wraps
// common.ErrInvalidArgument, and the file holds at most one byte more than that.
func (s *S3) PutIfAbsent(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if !s.putIfAbsentAllowed {
		return fmt.Errorf("s3: PutIfAbsent refused: endpoint is set and %s is not \"true\": %w", ConditionalPutSetting, common.ErrNotSupported)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	body, release, err := rewindableBody(ctx, data, maxPutSize)
	if err != nil {
		return err
	}
	defer release()

	opts := []request.Option{request.WithSetRequestHeaders(map[string]string{"If-None-Match": "*"})}
	if fips140.Enforced() {
		// The SDK's Content-MD5 cannot be computed here. The signature still
		// covers the SHA-256 of the body.
		opts = append(opts, noContentMD5)
	}
	_, err = s.svc.PutObjectWithContext(ctx, s.putObjectInput(key, body, metadata), opts...)
	switch {
	case err == nil:
		return nil
	case body.err != nil:
		// The SDK hides the error of a body from errors.Is.
		return body.err
	case body.mismatch:
		return fmt.Errorf("%w: the size of the body changed during the put", common.ErrInvalidArgument)
	}
	return createError(ctx, err, key)
}

// createError maps the failure of a PutObject with If-None-Match: *. The SDK
// error stays in the chain.
func createError(ctx context.Context, err error, key string) error {
	var rf awserr.RequestFailure
	if errors.As(err, &rf) {
		switch rf.StatusCode() {
		case http.StatusPreconditionFailed:
			return fmt.Errorf("%w: %s: %w", common.ErrAlreadyExists, key, err)
		case http.StatusConflict:
			return fmt.Errorf("%w: a conflicting request for %s was in flight: %w", common.ErrUnavailable, key, err)
		case http.StatusNotImplemented:
			return fmt.Errorf("%w: the service does not implement a conditional put: %w", common.ErrNotSupported, err)
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		// The SDK hides the error of the context from errors.Is.
		return fmt.Errorf("%w: %w", ctxErr, err)
	}
	return err
}

// rewindableBody returns data as a body the signer can hash and the SDK can
// send again, and a function that releases it. PutObject needs the length and
// the hash of the body before the first byte is sent, so a reader that cannot
// seek is copied to a temporary file. A body of more than limit bytes is refused
// with an error that wraps common.ErrInvalidArgument; of a reader that cannot
// seek, one byte past the limit is read and written. An error of data, or of
// ctx, is returned as it is.
func rewindableBody(ctx context.Context, data io.Reader, limit int64) (*sizedSeeker, func(), error) {
	if rs, ok := data.(io.ReadSeeker); ok {
		start, end, ok, err := seekExtent(rs)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			if end-start > limit {
				return nil, nil, bodyTooLarge(limit)
			}
			return &sizedSeeker{sizedReader: sizedReader{r: rs, size: end - start}, rs: rs, start: start}, func() {}, nil
		}
	}
	f, err := os.CreateTemp("", "objstore-s3-put-*")
	if err != nil {
		return nil, nil, err
	}
	release := func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}
	staged := false
	defer func() {
		if !staged { // also when data panics
			release()
		}
	}()
	// One byte past the limit tells a body that is too large from one that fits.
	size, err := io.Copy(f, io.LimitReader(contextReader{ctx, data}, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if size > limit {
		return nil, nil, bodyTooLarge(limit)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, nil, err
	}
	staged = true
	return &sizedSeeker{sizedReader: sizedReader{r: f, size: size}, rs: f}, release, nil
}

// bodyTooLarge refuses a body of more than limit bytes.
func bodyTooLarge(limit int64) error {
	return fmt.Errorf("%w: the body is larger than %d bytes, the most one put takes", common.ErrInvalidArgument, limit)
}

// contextReader reads from r until ctx is done, and then fails with the error
// of ctx. It cannot interrupt a Read that is blocked.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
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
