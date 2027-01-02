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
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/service/s3"
)

// S3 implements common.RangeReader.
var _ common.RangeReader = (*S3)(nil)

// GetRange implements common.RangeReader with one GetObject that carries a
// Range header. Offset, Length, Size and ETag come from the answer that
// carries the bytes, so they are of one revision.
//
// An endpoint that does not answer with a 206 and the range asked for, one that
// ignores the header and sends the whole object among them, is an error
// wrapping common.ErrNotSupported. So is an answer without an ETag: the caller
// could not tell two revisions apart.
func (s *S3) GetRange(ctx context.Context, key string, r common.ByteRange) (*common.RangeResult, error) {
	if s.svc == nil {
		return nil, common.ErrNotConfigured
	}
	if err := s.requireBucket(); err != nil {
		return nil, err
	}
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	// Resolve refuses an invalid range whatever the size, so it is checked
	// here before a request is sent.
	if _, _, err := r.Resolve(0); errors.Is(err, common.ErrInvalidArgument) {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var status int
	out, err := s.svc.GetObjectWithContext(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
		Range:  aws.String(rangeHeader(r)),
	}, recordStatus(&status))
	if err != nil {
		if isRangeNotSatisfiable(err) {
			return nil, s.rangeNotSatisfiable(ctx, key, r)
		}
		return nil, objectError(err, key)
	}
	res, err := rangeResult(out, status, r)
	if err != nil {
		_ = out.Body.Close()
		if fitsEmptyObject(out) {
			return nil, s.rangeNotSatisfiable(ctx, key, r)
		}
		return nil, err
	}
	return res, nil
}

// recordStatus writes the HTTP status of the answer to status. The output of a
// GetObject does not hold it.
func recordStatus(status *int) request.Option {
	return func(req *request.Request) {
		req.Handlers.Complete.PushBack(func(req *request.Request) {
			if req.HTTPResponse != nil {
				*status = req.HTTPResponse.StatusCode
			}
		})
	}
}

// rangeHeader returns the Range header of a valid r.
func rangeHeader(r common.ByteRange) string {
	switch {
	case r.Suffix:
		return fmt.Sprintf("bytes=-%d", r.Length)
	case r.Length == 0 || r.Length > math.MaxInt64-r.Offset:
		// No object reaches past the largest int64, so a range that does is
		// one with an open end.
		return fmt.Sprintf("bytes=%d-", r.Offset)
	}
	return fmt.Sprintf("bytes=%d-%d", r.Offset, r.Offset+r.Length-1)
}

// rangeResult builds the result from an answer to r with the given HTTP status.
// It returns an error wrapping common.ErrNotSupported when the answer is not a
// 206 with the range r selects in an object of the size the answer names, or
// names no ETag. On an error the caller still owns the body.
func rangeResult(out *s3.GetObjectOutput, status int, r common.ByteRange) (*common.RangeResult, error) {
	contentRange := aws.StringValue(out.ContentRange)
	if contentRange == "" {
		return nil, fmt.Errorf("%w: the endpoint ignores the Range header", common.ErrNotSupported)
	}
	if status != http.StatusPartialContent {
		return nil, fmt.Errorf("%w: the endpoint answers a range with status %d", common.ErrNotSupported, status)
	}
	first, last, size, ok := parseContentRange(contentRange)
	if !ok {
		return nil, fmt.Errorf("%w: the endpoint answers with Content-Range %q", common.ErrNotSupported, contentRange)
	}
	offset, length, err := r.Resolve(size)
	if err != nil || first != offset || last != offset+length-1 ||
		(out.ContentLength != nil && *out.ContentLength != length) {
		return nil, fmt.Errorf("%w: the endpoint answers %q with Content-Range %q and %d bytes",
			common.ErrNotSupported, rangeHeader(r), contentRange, aws.Int64Value(out.ContentLength))
	}
	etag := aws.StringValue(out.ETag)
	if strings.Trim(etag, `"`) == "" {
		return nil, fmt.Errorf("%w: the endpoint answers a range without an ETag", common.ErrNotSupported)
	}
	return &common.RangeResult{
		Body:   &exactBody{body: out.Body, left: length},
		Offset: offset,
		Length: length,
		Size:   size,
		ETag:   etag,
	}, nil
}

// exactBody hands on exactly the bytes of the range. An answer without a
// Content-Length can carry fewer, which is an error wrapping
// io.ErrUnexpectedEOF, or more, which is an error wrapping
// common.ErrNotSupported.
//
// The Read after the last byte of the range looks for a further one. The Read
// that returns the last byte does not, so a caller that reads the length of the
// range and closes the body never waits for the end of the answer.
type exactBody struct {
	body io.ReadCloser
	left int64
	end  error // what follows the range, once it is known
}

func (b *exactBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		return 0, b.readEnd()
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.body.Read(p)
	b.left -= int64(n)
	if errors.Is(err, io.EOF) && b.left > 0 {
		return n, fmt.Errorf("%w: the answer ends %d bytes before the end of the range", io.ErrUnexpectedEOF, b.left)
	}
	return n, err
}

// readEnd returns io.EOF when the answer ends with the range.
func (b *exactBody) readEnd() error {
	if b.end != nil {
		return b.end
	}
	var next [1]byte
	n, err := b.body.Read(next[:])
	if n > 0 {
		err = fmt.Errorf("%w: the answer carries more bytes than the range", common.ErrNotSupported)
	}
	b.end = err
	return err
}

func (b *exactBody) Close() error { return b.body.Close() }

// parseContentRange reads a Content-Range of the form "bytes first-last/size",
// with the unit in any case.
// ok is false for any other form, one without the size ("*") among them.
func parseContentRange(v string) (first, last, size int64, ok bool) {
	unit, v, _ := strings.Cut(v, " ")
	span, total, hasSize := strings.Cut(v, "/")
	from, to, hasLast := strings.Cut(span, "-")
	if !strings.EqualFold(unit, "bytes") || !hasSize || !hasLast {
		return 0, 0, 0, false
	}
	first, errFirst := strconv.ParseInt(from, 10, 64)
	last, errLast := strconv.ParseInt(to, 10, 64)
	size, errSize := strconv.ParseInt(total, 10, 64)
	return first, last, size, errors.Join(errFirst, errLast, errSize) == nil
}

// isRangeNotSatisfiable reports whether err is an answer with status 416.
func isRangeNotSatisfiable(err error) bool {
	var rf awserr.RequestFailure
	return errors.As(err, &rf) && rf.StatusCode() == http.StatusRequestedRangeNotSatisfiable
}

// fitsEmptyObject reports whether out can be the answer for an empty object: it
// carries no byte, and its Content-Range, if there is one, names the size 0. An
// endpoint may answer a range of an empty object with a 200 or a 206 in place
// of a 416. An answer without a byte that names a larger size contradicts
// itself.
func fitsEmptyObject(out *s3.GetObjectOutput) bool {
	if out.ContentLength == nil || *out.ContentLength != 0 {
		return false
	}
	contentRange := aws.StringValue(out.ContentRange)
	return contentRange == "" || strings.HasSuffix(contentRange, "/0")
}

// rangeNotSatisfiable returns the error for a range the service could not
// satisfy. The SDK does not hand on the size a 416 names, so the size is from
// a HeadObject, and it is the size of the revision that request finds. When r
// can be satisfied at that size, the object was replaced between the two
// requests, and the error wraps common.ErrUnavailable. A replacement that r
// does not fit either is not told apart from no replacement. An answer without
// a size is an error wrapping common.ErrNotSupported.
func (s *S3) rangeNotSatisfiable(ctx context.Context, key string, r common.ByteRange) error {
	head, err := s.svc.HeadObjectWithContext(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return objectError(err, key)
	}
	if head.ContentLength == nil || *head.ContentLength < 0 {
		return fmt.Errorf("%w: the endpoint refuses the range and does not name the size of %s", common.ErrNotSupported, key)
	}
	if _, _, err := r.Resolve(*head.ContentLength); err != nil {
		return err
	}
	return fmt.Errorf("%w: %s changed during the ranged read", common.ErrUnavailable, key)
}
