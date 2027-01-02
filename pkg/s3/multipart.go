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
	"bytes"
	"context"
	"crypto/fips140"
	"crypto/md5" //nolint:gosec // Content-MD5 is part of the S3 API
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// errPartSize is returned when a part's reader does not yield the declared
// number of bytes.
var errPartSize = fmt.Errorf("%w: part is not the declared size", common.ErrInvalidArgument)

// errUnexpectedRequest is returned when the signing step is handed a request
// that is not an HTTP request.
var errUnexpectedRequest = errors.New("s3: unexpected request type")

// sizedReader yields exactly size bytes of r and fails if r holds fewer or
// more, so a part is never sent with a length that differs from its body. It
// remembers why it failed, because the SDK wraps the errors of a body.
type sizedReader struct {
	r        io.Reader
	size     int64
	n        int64
	err      error // the failure of r itself
	mismatch bool  // r held fewer or more than size bytes
}

func (s *sizedReader) Read(p []byte) (int, error) {
	remaining := s.size - s.n
	if remaining == 0 {
		var extra [1]byte
		n, err := io.ReadFull(s.r, extra[:])
		switch {
		case n > 0:
			s.mismatch = true
			return 0, errPartSize
		case err == io.EOF:
			return 0, io.EOF
		default:
			s.err = err
			return 0, err
		}
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := s.r.Read(p)
	s.n += int64(n)
	switch {
	case err == nil:
		return n, nil
	case err == io.EOF && s.n < s.size:
		s.mismatch = true
		return n, errPartSize
	case err == io.EOF:
		return n, nil
	default:
		s.err = err
		return n, err
	}
}

// sizedSeeker is a sizedReader over an io.ReadSeeker that can be rewound, so
// the v4 signer can hash the part and the SDK can resend it without the part
// ever being copied. It exposes the size bytes that follow start, the offset of
// rs when the upload began; the caller's reader is not read past them.
type sizedSeeker struct {
	sizedReader
	rs    io.ReadSeeker
	start int64
}

// Read fails for good once the part has failed. The v4 signer ignores a read
// error while it hashes the body and then sends the body anyway, so the
// failure has to outlive the rewind that follows the hashing pass: a part that
// is not the declared size must not reach the service as a complete request.
func (s *sizedSeeker) Read(p []byte) (int, error) {
	switch {
	case s.err != nil:
		return 0, s.err
	case s.mismatch:
		return 0, errPartSize
	}
	return s.sizedReader.Read(p)
}

// Seek positions the part, not the underlying reader: offsets run from 0 to
// size and are mapped onto rs.
func (s *sizedSeeker) Seek(offset int64, whence int) (int64, error) {
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = s.n + offset
	case io.SeekEnd:
		target = s.size + offset
	default:
		return 0, fmt.Errorf("%w: seek whence %d", common.ErrInvalidArgument, whence)
	}
	if target < 0 || target > s.size {
		return 0, fmt.Errorf("%w: seek to %d outside the %d byte part", common.ErrInvalidArgument, target, s.size)
	}
	if _, err := s.rs.Seek(s.start+target, io.SeekStart); err != nil {
		s.err = err
		return 0, err
	}
	s.n = target
	return target, nil
}

// errUnsignedPlain is returned for a part whose body cannot be rewound when the
// endpoint is not https.
var errUnsignedPlain = fmt.Errorf("%w: a part body that cannot be seeked is sent with an unsigned payload, which needs an https endpoint", common.ErrInvalidArgument)

// unsignedPayload sends the request with X-Amz-Content-Sha256 set to
// UNSIGNED-PAYLOAD. The v4 signer otherwise hashes the body, which means
// reading it twice, and a streamed part body cannot be read twice without
// buffering the part in memory or spooling its plaintext to disk. The header
// is still covered by the request signature; what is given up is the payload
// hash, so integrity in transit rests on TLS. Over plain http nothing would vouch for the payload, so the request is refused
// there.
func unsignedPayload(o *s3.Options) {
	o.APIOptions = append(o.APIOptions,
		v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware,
		func(stack *middleware.Stack) error {
			// The scheme is known once the endpoint is resolved, and the
			// checksum step of the SDK that follows fails over http.
			return stack.Finalize.Insert(middleware.FinalizeMiddlewareFunc("objstoreUnsignedNeedsHTTPS",
				func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
					if req, ok := in.Request.(*smithyhttp.Request); ok && req.URL.Scheme != "https" {
						return middleware.FinalizeOutput{}, middleware.Metadata{}, errUnsignedPlain
					}
					return next.HandleFinalize(ctx, in)
				}), endpointStep, middleware.After)
		})
}

// endpointStep is the ID of the SDK middleware that resolves the endpoint. A
// step inserted after it runs before the SDK computes a checksum and the
// payload hash, and before the request is signed.
const endpointStep = "ResolveEndpointV2"

// signedPayload sends the request with the SHA-256 of its body in
// X-Amz-Content-Sha256, over https as well, and with the CRC32 of the body in a
// signed header where the checksum policy of the endpoint asks for one. The SDK
// has no way to send both over https: there it puts the checksum in a trailer
// and leaves the payload unsigned. The body is read twice, once for both sums
// and once to send it, so it must be seekable.
func signedPayload(o *s3.Options) { signPayload(o, false) }

// ctxReader reads from r until ctx is done. A part can hold 5 GiB, and hashing it
// must stop when the caller gives up.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// signPayload is signedPayload, with the MD5 of the body in a signed
// Content-MD5 header as well when withMD5 is set.
func signPayload(o *s3.Options, withMD5 bool) {
	sums := sendsChecksum(*o)
	o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
		return stack.Finalize.Insert(middleware.FinalizeMiddlewareFunc("objstoreSignedPayload",
			func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
				req, ok := in.Request.(*smithyhttp.Request)
				if !ok {
					return middleware.FinalizeOutput{}, middleware.Metadata{}, fmt.Errorf("%w: %T", errUnexpectedRequest, in.Request)
				}
				sum, crc := sha256.New(), crc32.NewIEEE()
				writers := []io.Writer{sum}
				if sums {
					writers = append(writers, crc)
				}
				var digest hash.Hash
				if withMD5 {
					digest = md5.New() //nolint:gosec // Content-MD5 is part of the S3 API, not a security measure
					writers = append(writers, digest)
				}
				if stream := req.GetStream(); stream != nil {
					if _, err := io.Copy(io.MultiWriter(writers...), ctxReader{ctx: ctx, r: stream}); err != nil {
						return middleware.FinalizeOutput{}, middleware.Metadata{}, fmt.Errorf("s3: hash the part: %w", err)
					}
					if err := req.RewindStream(); err != nil {
						return middleware.FinalizeOutput{}, middleware.Metadata{}, fmt.Errorf("s3: rewind the part: %w", err)
					}
				}
				// The SDK keeps a hash and a checksum that are already there.
				if sums {
					req.Header.Set("X-Amz-Checksum-Crc32", base64.StdEncoding.EncodeToString(crc.Sum(nil)))
				}
				if withMD5 {
					req.Header.Set("Content-Md5", base64.StdEncoding.EncodeToString(digest.Sum(nil)))
				}
				return next.HandleFinalize(v4.SetPayloadHash(ctx, hex.EncodeToString(sum.Sum(nil))), in)
			}), endpointStep, middleware.After)
	})
}

// sendsChecksum reports whether the checksum policy of the client is to send
// one with every request that can carry it. configureClient sets the policy:
// the SDK default on AWS, and only where the API requires one elsewhere, unless
// the SDK configuration of a custom endpoint names when_supported explicitly.
func sendsChecksum(o s3.Options) bool {
	return o.RequestChecksumCalculation == aws.RequestChecksumCalculationWhenSupported
}

// withoutChecksum sends a request with a checksum only where the API requires
// one. The parts of an explicit upload go this way: S3 completes an upload that
// names a checksum algorithm only with the parts 1, 2, 3 and so on, and the
// caller may complete with any of the parts it sent.
func withoutChecksum(o *s3.Options) {
	o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
}

// signedPart is signedPayload for a part of an explicit upload. A bucket with an
// Object Lock retention refuses a part that has neither a checksum nor a
// Content-MD5, so the part has a Content-MD5 on AWS under every checksum policy.
// Another endpoint gets one only under a policy that sends checksums: its API
// requires none for a part. A directory bucket takes no Content-MD5, see
// UploadPart.
//
// FIPS 140 mode does not allow MD5, so there the part has neither, and a bucket
// with an Object Lock retention refuses it. A checksum cannot take its place: S3
// refuses one on a part whose upload names no algorithm, see withoutChecksum.
func signedPart(o *s3.Options) {
	withMD5 := isAWSEndpoint(aws.ToString(o.BaseEndpoint)) || sendsChecksum(*o)
	withoutChecksum(o)
	signPayload(o, withMD5 && !fips140.Enabled())
}

// nameChecksum names on the create of an automatic upload the checksum that its
// parts carry under the policy of the endpoint: S3 wants the algorithm of a part to match the
// one of its upload. The type is the checksum of the full object, because the
// other one needs the checksum of every part in the completion, and
// common.CompletedPart does not hold it.
func (s *S3) nameChecksum(create *s3.CreateMultipartUploadInput) {
	client, ok := s.svc.(interface{ Options() s3.Options })
	if ok && sendsChecksum(client.Options()) {
		create.ChecksumAlgorithm = types.ChecksumAlgorithmCrc32
		create.ChecksumType = types.ChecksumTypeFullObject
	}
}

// partBody returns the reader to send for a part, the sizedReader that
// reports how it failed, and the request options the body needs. A seekable
// caller reader is sent as a rewindable view of the part, with its hash in the
// signature; any other reader is streamed with an unsigned payload, over https
// only. Neither names a checksum algorithm, see withoutChecksum.
func partBody(data io.Reader, size int64) (io.Reader, *sizedReader, []func(*s3.Options), error) {
	if rs, ok := data.(io.ReadSeeker); ok {
		start, end, ok, err := seekExtent(rs)
		if err != nil {
			return nil, nil, nil, err
		}
		if ok {
			// The signer only reads as many bytes as the request declares, so a
			// reader of another length is caught here, before anything is sent.
			if end-start != size {
				return nil, nil, nil, errPartSize
			}
			body := &sizedSeeker{sizedReader: sizedReader{r: rs, size: size}, rs: rs, start: start}
			return body, &body.sizedReader, []func(*s3.Options){signedPart}, nil
		}
	}
	body := &sizedReader{r: data, size: size}
	return body, body, []func(*s3.Options){withoutChecksum, unsignedPayload}, nil
}

// seekExtent reports the current offset of rs and the offset of its end, and
// leaves rs where it was. ok is false, with a nil error, for a reader that
// implements io.Seeker but cannot seek (os.Stdin, a pipe): the caller streams
// it. The error is a *seekRestoreError when rs moved and could not be put back:
// the caller must send nothing.
func seekExtent(rs io.ReadSeeker) (start, end int64, ok bool, err error) {
	start, err = rs.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, 0, false, nil
	}
	end, err = rs.Seek(0, io.SeekEnd)
	if err != nil {
		// A failed SeekEnd may still have moved the reader: put it back,
		// and only stream it if it is back where it was.
		if _, backErr := rs.Seek(start, io.SeekStart); backErr != nil {
			return 0, 0, false, &seekRestoreError{Offset: start, Err: backErr}
		}
		return 0, 0, false, nil
	}
	if _, backErr := rs.Seek(start, io.SeekStart); backErr != nil {
		return 0, 0, false, &seekRestoreError{Offset: start, Err: backErr}
	}
	return start, end, true, nil
}

// seekRestoreError reports that a reader was moved to measure its length and
// could not be put back where it was. Nothing is sent: the body would start at
// the wrong offset and could overwrite an object with truncated data.
type seekRestoreError struct {
	Offset int64
	Err    error
}

func (e *seekRestoreError) Error() string {
	return fmt.Sprintf("s3: restore reader to offset %d: %v", e.Offset, e.Err)
}

func (e *seekRestoreError) Unwrap() error { return e.Err }

// uploadError maps the service errors of a call on an upload.
func uploadError(err error, uploadID string) error {
	switch awsCode(err) {
	case "":
		return err
	case codeNoSuchUpload:
		return fmt.Errorf("%w: %s", common.ErrUploadNotFound, uploadID)
	case codeInvalidPart:
		return fmt.Errorf("%w: %v", common.ErrPartMismatch, err)
	case codeInvalidPartOrder:
		return fmt.Errorf("%w: %v", common.ErrInvalidPartOrder, err)
	case codeEntityTooSmall:
		return fmt.Errorf("%w: %v", common.ErrPartTooSmall, err)
	case codeEntityTooLarge:
		return fmt.Errorf("%w: %v", common.ErrPartTooLarge, err)
	}
	return err
}

const (
	// defaultMultipartThreshold is the size above which Put switches to a
	// multipart upload: 5 GiB, the largest single PutObject S3 accepts.
	defaultMultipartThreshold = int64(common.MaxPartSize)
	// defaultPartSize is the smallest part an automatic multipart Put uses;
	// larger objects get larger parts so they fit in common.MaxParts.
	defaultPartSize = int64(64 << 20)
	// maxObjectSize is the largest object a multipart upload can hold:
	// common.MaxParts parts of common.MaxPartSize bytes, about 48.8 TiB.
	maxObjectSize = int64(common.MaxParts) * int64(common.MaxPartSize)
	// defaultAbortTimeout bounds the abort that cleans up a failed automatic
	// multipart Put. The abort runs detached from the caller's context, so it
	// still runs after a cancel, and the client sets no request timeout of
	// its own: without this bound a stalled endpoint would hold it forever.
	defaultAbortTimeout = 30 * time.Second
)

func (s *S3) threshold() int64 {
	if s.multipartThreshold > 0 {
		return s.multipartThreshold
	}
	return defaultMultipartThreshold
}

// autoPartSize picks the part size for an automatic multipart upload of size
// bytes: at least floor (defaultPartSize when floor is zero, never under
// common.MinPartSize), raised to a whole MiB that keeps the part count within
// common.MaxParts. An object over maxObjectSize, which would need more than
// common.MaxParts parts of common.MaxPartSize, is errObjectTooLarge.
func autoPartSize(size, floor int64) (int64, error) {
	if size > maxObjectSize {
		return 0, fmt.Errorf("%w: %d bytes, maximum is %d", errObjectTooLarge, size, maxObjectSize)
	}
	if floor <= 0 {
		floor = defaultPartSize
	}
	floor = max(floor, int64(common.MinPartSize))
	const mib = int64(1 << 20)
	need := (size + common.MaxParts - 1) / common.MaxParts
	need = (need + mib - 1) / mib * mib
	return min(max(floor, need), int64(common.MaxPartSize)), nil
}

// partNumber32 converts a part number to the SDK's int32, refusing one
// outside 1..common.MaxParts so the conversion cannot overflow.
func partNumber32(n int) (int32, error) {
	if n < 1 || n > common.MaxParts {
		return 0, fmt.Errorf("%w: part number %d, must be 1..%d", common.ErrInvalidArgument, n, common.MaxParts)
	}
	return int32(n), nil
}

// partWindow is the [start, start+size) window of a seekable source, read as
// one part's body. Unlike sizedSeeker it stops at the window's end without
// probing the bytes that belong to the next part; a source that ends early
// is errPartSize.
type partWindow struct {
	rs    io.ReadSeeker
	start int64
	size  int64
	n     int64
}

func (w *partWindow) Read(p []byte) (int, error) {
	remaining := w.size - w.n
	if remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := w.rs.Read(p)
	w.n += int64(n)
	if err == io.EOF {
		if w.n < w.size {
			return n, errPartSize
		}
		return n, nil
	}
	return n, err
}

func (w *partWindow) Seek(offset int64, whence int) (int64, error) {
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = w.n + offset
	case io.SeekEnd:
		target = w.size + offset
	default:
		return 0, fmt.Errorf("%w: seek whence %d", common.ErrInvalidArgument, whence)
	}
	if target < 0 || target > w.size {
		return 0, fmt.Errorf("%w: seek to %d outside the %d byte part", common.ErrInvalidArgument, target, w.size)
	}
	if _, err := w.rs.Seek(w.start+target, io.SeekStart); err != nil {
		return 0, err
	}
	w.n = target
	return target, nil
}

// abortTimeoutOrDefault is the bound on the cleanup abort of a failed
// automatic multipart Put.
func (s *S3) abortTimeoutOrDefault() time.Duration {
	if s.abortTimeout > 0 {
		return s.abortTimeout
	}
	return defaultAbortTimeout
}

// abortFailed aborts the upload that failed with err, bounded by the abort
// timeout, and returns err. A failed abort is added as text only, so the caller
// finds the class of err and not that of the cleanup. This includes an abort that
// ran into its timeout: the request itself did not.
func (s *S3) abortFailed(ctx context.Context, bucket, key, id *string, err error) error {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.abortTimeoutOrDefault())
	defer cancel()
	if _, aerr := s.svc.AbortMultipartUpload(actx, &s3.AbortMultipartUploadInput{
		Bucket: bucket, Key: key, UploadId: id,
	}); errors.Is(aerr, context.DeadlineExceeded) {
		return fmt.Errorf("%w (cleanup: abort of the upload timed out)", err)
	} else if aerr != nil {
		return fmt.Errorf("%w (cleanup: abort of the upload failed: %s)", err, uploadError(aerr, aws.ToString(id)).Error())
	}
	return err
}

// putMultipart uploads the size bytes of rs from start as a multipart upload
// carrying in's key, metadata and storage class. Parts are streamed from rs
// one at a time, so no more than the SDK's signing buffer is held in memory.
// Any failure after the upload is created aborts it.
func (s *S3) putMultipart(ctx context.Context, in *s3.PutObjectInput, rs io.ReadSeeker, start, size int64) error {
	partSize, err := autoPartSize(size, s.partSize)
	if err != nil {
		return err
	}
	return s.uploadParts(ctx, in, func(upload uploadPartFunc) error {
		for off := int64(0); off < size; off += partSize {
			length := min(partSize, size-off)
			body := &partWindow{rs: rs, start: start + off, size: length}
			if _, err := body.Seek(0, io.SeekStart); err != nil {
				return err
			}
			if err := upload(body, length); err != nil {
				return err
			}
		}
		return nil
	})
}

// uploadPartFunc sends the size bytes of body as the next part of an upload.
type uploadPartFunc func(body io.ReadSeeker, size int64) error

// uploadParts creates a multipart upload carrying in's key, content headers,
// metadata and storage class, has parts send its parts in order, and completes
// it. Any failure after the upload is created, an error of parts included,
// aborts it, bounded by the abort timeout.
func (s *S3) uploadParts(ctx context.Context, in *s3.PutObjectInput, parts func(upload uploadPartFunc) error) error {
	create := &s3.CreateMultipartUploadInput{
		Bucket:          in.Bucket,
		Key:             in.Key,
		ContentType:     in.ContentType,
		ContentEncoding: in.ContentEncoding,
		Metadata:        in.Metadata,
		StorageClass:    in.StorageClass,
	}
	s.nameChecksum(create)
	out, err := s.svc.CreateMultipartUpload(ctx, create)
	if err != nil {
		return objectError(err, aws.ToString(in.Key))
	}
	id := out.UploadId
	fail := func(err error) error { return s.abortFailed(ctx, in.Bucket, in.Key, id, err) }
	var completed []types.CompletedPart
	err = parts(func(body io.ReadSeeker, size int64) error {
		n, err := partNumber32(len(completed) + 1)
		if err != nil {
			return err
		}
		up, err := s.svc.UploadPart(ctx, &s3.UploadPartInput{
			Bucket:        in.Bucket,
			Key:           in.Key,
			UploadId:      id,
			PartNumber:    aws.Int32(n),
			ContentLength: aws.Int64(size),
			Body:          body,
		}, signedPayload)
		if err != nil {
			if errors.Is(err, errPartSize) {
				return errPartSize
			}
			return uploadError(err, aws.ToString(id))
		}
		completed = append(completed, types.CompletedPart{ETag: up.ETag, PartNumber: aws.Int32(n), ChecksumCRC32: up.ChecksumCRC32})
		return nil
	})
	if err != nil {
		return fail(err)
	}
	_, err = s.svc.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          in.Bucket,
		Key:             in.Key,
		UploadId:        id,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		return fail(uploadError(err, aws.ToString(id)))
	}
	return nil
}

// maxCopyObjectSize is the largest source S3 CopyObject accepts. A larger
// object is copied part by part with UploadPartCopy.
const maxCopyObjectSize = int64(5) << 30

// Codes of an endpoint that does not answer the query for object annotations, see
// hasAnnotations.
const (
	codeNotImplemented   = "NotImplemented"
	codeMethodNotAllowed = "MethodNotAllowed"
)

// Codes of a request refused because the object is not the one its ETag names.
const (
	codePreconditionFailed  = "PreconditionFailed"
	codeConditionalConflict = "ConditionalRequestConflict"
)

// ErrObjectChanged is returned by UpdateMetadata for an object that another
// writer changed while it was copied. The object keeps what that writer
// stored, and the update can be tried again. It wraps
// common.ErrFailedPrecondition, so a remote client gets a failed precondition.
var ErrObjectChanged = fmt.Errorf("s3: the object changed during the metadata update: %w", common.ErrFailedPrecondition)

// errNoSourceETag is the error for a copy of an object whose ETag is not known: a
// write in the meantime could not be detected.
var errNoSourceETag = errors.New("s3: a metadata update needs the ETag of the object, which the endpoint does not name")

// copyMultipart copies the size-byte object named by in.CopySource onto
// in.Key as a multipart upload of UploadPartCopy ranges, carrying the
// metadata, content headers and storage class in names. head is the answer that
// described the source. Its ETag pins every part copy, so the parts never mix
// two versions, and the completion, so an object written over the source in the
// meantime fails the copy and is kept. Without an ETag nothing is sent and
// errNoSourceETag is returned. Any failure after the upload is created, a refused
// completion (412 or 409) included, aborts it, bounded by the abort timeout.
//
// The upload names the encryption and the Object Lock settings of the source, and
// full control for its owner, see ownerGrant. A source whose encryption it cannot
// name, whose ACL grants anything else, or whose lock or ACL cannot be read, is
// refused before the upload is created.
//
// The object's tags are read first and carried by the upload. An upload cannot
// carry annotations, so an object that has any is refused with an error that
// wraps common.ErrNotSupported. A failure to read either stops the copy before
// the upload is created.
//
// A write can keep the ETag, so the object is read again directly before the
// completion, see unchanged, and a change aborts the upload with
// ErrObjectChanged. S3 has no condition on anything but the ETag: a change that
// keeps it, made between that second read and the end of the completion, is not
// detected and is lost.
func (s *S3) copyMultipart(ctx context.Context, in *s3.CopyObjectInput, head *s3.HeadObjectOutput) error {
	start := time.Now()
	key, size, etag := aws.ToString(in.Key), aws.ToInt64(head.ContentLength), head.ETag
	if aws.ToString(etag) == "" {
		return fmt.Errorf("%w: %s", errNoSourceETag, key)
	}
	partSize, err := autoPartSize(size, s.partSize)
	if err != nil {
		return err
	}
	tagging, err := s.objectTagging(ctx, in.Bucket, in.Key)
	if err != nil {
		return err
	}
	annotated, err := s.hasAnnotations(ctx, in.Bucket, in.Key)
	if err != nil {
		return err
	}
	if annotated {
		return fmt.Errorf("%w: %s has annotations and is over 5 GiB, and a multipart copy cannot keep them", common.ErrNotSupported, key)
	}
	sse, err := encryptionOf(head, key, "multipart copy")
	if err != nil {
		return err
	}
	lock, err := s.objectLock(ctx, in.Bucket, in.Key, head, start)
	if err != nil {
		return err
	}
	grant, err := s.ownerGrant(ctx, in.Bucket, in.Key)
	if err != nil {
		return err
	}
	create := &s3.CreateMultipartUploadInput{
		Bucket:                    in.Bucket,
		Key:                       in.Key,
		ContentType:               in.ContentType,
		ContentEncoding:           in.ContentEncoding,
		CacheControl:              in.CacheControl,
		ContentDisposition:        in.ContentDisposition,
		ContentLanguage:           in.ContentLanguage,
		Expires:                   in.Expires,
		WebsiteRedirectLocation:   in.WebsiteRedirectLocation,
		Metadata:                  in.Metadata,
		StorageClass:              in.StorageClass,
		Tagging:                   tagging,
		ServerSideEncryption:      sse.algorithm,
		SSEKMSKeyId:               sse.kmsKeyID,
		BucketKeyEnabled:          sse.bucketKey,
		ObjectLockMode:            lock.mode,
		ObjectLockRetainUntilDate: lock.until,
		ObjectLockLegalHoldStatus: lock.hold,

		ObjectLockEventHold:              lock.event,
		ObjectLockEventHoldDurationDays:  lock.days,
		ObjectLockEventHoldDurationYears: lock.years,
	}
	var out *s3.CreateMultipartUploadOutput
	err = withOwnerGrant(grant, func(grant *string) (err error) {
		create.GrantFullControl = grant
		out, err = s.svc.CreateMultipartUpload(ctx, create)
		return err
	})
	if err != nil {
		return objectError(err, key)
	}
	id := out.UploadId
	fail := func(err error) error { return s.abortFailed(ctx, in.Bucket, in.Key, id, err) }
	completed := make([]types.CompletedPart, 0, (size+partSize-1)/partSize)
	for n, off := int32(1), int64(0); off < size; n, off = n+1, off+partSize {
		last := min(off+partSize, size) - 1
		up, err := s.svc.UploadPartCopy(ctx, &s3.UploadPartCopyInput{
			Bucket:            in.Bucket,
			Key:               in.Key,
			UploadId:          id,
			PartNumber:        aws.Int32(n),
			CopySource:        in.CopySource,
			CopySourceRange:   aws.String(fmt.Sprintf("bytes=%d-%d", off, last)),
			CopySourceIfMatch: etag,
		})
		if err != nil {
			return fail(changedError(objectError(err, key)))
		}
		var partETag *string
		if up != nil && up.CopyPartResult != nil {
			partETag = up.CopyPartResult.ETag
		}
		completed = append(completed, types.CompletedPart{ETag: partETag, PartNumber: aws.Int32(n)})
	}
	// Nothing may come between this check and the completion: S3 does not guard
	// the time that remains.
	if err := s.unchanged(ctx, in, sourceState{head: head, tagging: tagging, lock: lock, grant: grant, start: start}); err != nil {
		return fail(err)
	}
	_, err = s.svc.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          in.Bucket,
		Key:             in.Key,
		UploadId:        id,
		IfMatch:         etag,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		return fail(changedError(uploadError(err, aws.ToString(id))))
	}
	return nil
}

// changedError makes the refusal of a request that names an ETag wrap
// ErrObjectChanged as well.
func changedError(err error) error {
	var resp *smithyhttp.ResponseError
	switch code := awsCode(err); {
	case code == codePreconditionFailed, code == codeConditionalConflict,
		// The answer to a HEAD request has no body to hold a code.
		errors.As(err, &resp) && resp.HTTPStatusCode() == http.StatusPreconditionFailed:
		return fmt.Errorf("%w: %w", ErrObjectChanged, err)
	}
	return err
}

// sourceState is what a copy read of its source. A single copy leaves tagging and
// grant out: S3 copies the tags itself, and the ACL is read directly before.
type sourceState struct {
	head    *s3.HeadObjectOutput
	tagging *string
	lock    objectLock
	grant   *string   // of the owner
	start   time.Time // time that lock is relative to
}

// unchanged returns ErrObjectChanged when the object that in copies is no longer
// as was describes it: another version, written again, or with other metadata,
// storage class, encryption, tags, grants or Object Lock settings, or with
// annotations.
// All of these can change while the ETag stays.
func (s *S3) unchanged(ctx context.Context, in *s3.CopyObjectInput, was sourceState) error {
	key := aws.ToString(in.Key)
	annotated, err := s.hasAnnotations(ctx, in.Bucket, in.Key)
	if err != nil {
		return err
	}
	if annotated {
		return fmt.Errorf("%w: %s has annotations now", ErrObjectChanged, key)
	}
	tagging, err := s.objectTagging(ctx, in.Bucket, in.Key)
	if err != nil {
		return err
	}
	if aws.ToString(tagging) != aws.ToString(was.tagging) {
		return fmt.Errorf("%w: %s has other tags now", ErrObjectChanged, key)
	}
	switch grant, err := s.ownerGrant(ctx, in.Bucket, in.Key); {
	case errors.Is(err, common.ErrNotSupported):
		return fmt.Errorf("%w: %s has other grants now: %w", ErrObjectChanged, key, err)
	case err != nil:
		return err
	case aws.ToString(grant) != aws.ToString(was.grant):
		return fmt.Errorf("%w: %s has another owner now", ErrObjectChanged, key)
	}
	// HEAD comes after the tags: it also shows a write that brought its own.
	return s.sameVersion(ctx, in, was)
}

// sameVersion reads the object that in copies again and returns ErrObjectChanged
// when its HEAD answer or its Object Lock settings are not those in was.
func (s *S3) sameVersion(ctx context.Context, in *s3.CopyObjectInput, was sourceState) error {
	key := aws.ToString(in.Key)
	now, err := s.svc.HeadObject(ctx, &s3.HeadObjectInput{Bucket: in.Bucket, Key: in.Key, IfMatch: was.head.ETag})
	if err != nil {
		return fmt.Errorf("s3: read the object again: %w", changedError(objectError(err, key)))
	}
	if what := headChange(was.head, now); what != "" {
		return fmt.Errorf("%w: %s has another %s now", ErrObjectChanged, key, what)
	}
	lock, err := s.objectLock(ctx, in.Bucket, in.Key, now, was.start)
	if err != nil {
		return err
	}
	if !lock.equal(was.lock) {
		return fmt.Errorf("%w: %s has other Object Lock settings now", ErrObjectChanged, key)
	}
	return nil
}

// headChange names the first difference between two HEAD answers for an object,
// or is empty when they describe the same one.
func headChange(was, now *s3.HeadObjectOutput) string {
	switch {
	case aws.ToString(now.ETag) != aws.ToString(was.ETag):
		return "ETag"
	case aws.ToString(now.VersionId) != aws.ToString(was.VersionId):
		return "version"
	case !maps.Equal(now.Metadata, was.Metadata):
		return "user metadata"
	case aws.ToString(now.ContentType) != aws.ToString(was.ContentType):
		return "content type"
	case aws.ToString(now.ContentEncoding) != aws.ToString(was.ContentEncoding):
		return "content encoding"
	case aws.ToString(now.CacheControl) != aws.ToString(was.CacheControl):
		return "cache control"
	case aws.ToString(now.ContentDisposition) != aws.ToString(was.ContentDisposition):
		return "content disposition"
	case aws.ToString(now.ContentLanguage) != aws.ToString(was.ContentLanguage):
		return "content language"
	case aws.ToString(now.ExpiresString) != aws.ToString(was.ExpiresString),
		!aws.ToTime(now.Expires).Equal(aws.ToTime(was.Expires)):
		return "expiry date"
	case aws.ToString(now.WebsiteRedirectLocation) != aws.ToString(was.WebsiteRedirectLocation):
		return "website redirect"
	case now.StorageClass != was.StorageClass:
		return "storage class"
	case now.ServerSideEncryption != was.ServerSideEncryption,
		aws.ToString(now.SSEKMSKeyId) != aws.ToString(was.SSEKMSKeyId),
		aws.ToBool(now.BucketKeyEnabled) != aws.ToBool(was.BucketKeyEnabled),
		aws.ToString(now.SSECustomerAlgorithm) != aws.ToString(was.SSECustomerAlgorithm):
		return "encryption"
	case !aws.ToTime(now.LastModified).Equal(aws.ToTime(was.LastModified)):
		return "modification time"
	}
	return ""
}

// sseSettings is the server-side encryption that a copy of an object names.
type sseSettings struct {
	algorithm types.ServerSideEncryption
	kmsKeyID  *string
	bucketKey *bool
}

// encryptionOf returns the settings that repeat the encryption head reports for
// the object named key. Encryption that a copy cannot repeat is an error that
// wraps common.ErrNotSupported and names the kind of copy.
func encryptionOf(head *s3.HeadObjectOutput, key, kind string) (sseSettings, error) {
	var sse sseSettings
	if aws.ToString(head.SSECustomerAlgorithm) != "" {
		return sse, fmt.Errorf("%w: %s is encrypted with a key of the customer, which a %s needs", common.ErrNotSupported, key, kind)
	}
	switch alg := head.ServerSideEncryption; alg {
	case "", types.ServerSideEncryptionAes256:
	case types.ServerSideEncryptionAwsKms, types.ServerSideEncryptionAwsKmsDsse:
		if aws.ToString(head.SSEKMSKeyId) == "" {
			return sse, fmt.Errorf("%w: %s has %s encryption and the endpoint does not name its key", common.ErrNotSupported, key, alg)
		}
		sse.kmsKeyID = head.SSEKMSKeyId
		// S3 reports a bucket key only when there is one. Dual-layer
		// encryption has none.
		if alg == types.ServerSideEncryptionAwsKms {
			sse.bucketKey = aws.Bool(aws.ToBool(head.BucketKeyEnabled))
		}
	default:
		return sse, fmt.Errorf("%w: %s has %s encryption, which a %s cannot keep", common.ErrNotSupported, key, alg, kind)
	}
	sse.algorithm = head.ServerSideEncryption
	return sse, nil
}

// maxSubresourceSize is the largest answer to a tagging or an annotation query
// that is read. A page holds at most 1000 annotations of under 4 KiB each.
const maxSubresourceSize = 4 << 20

// Root elements of the subresource answers that are read. The API reference
// names the annotation list ListObjectAnnotationsOutput; the lists of S3 are
// otherwise named with Result, so both are known.
const (
	taggingRoot           = "Tagging"
	annotationsRoot       = "ListObjectAnnotationsOutput"
	annotationsResultRoot = "ListObjectAnnotationsResult"
)

// knownXML refuses a successful answer that is not an XML document whose root
// is one of roots, and any answer over maxSubresourceSize, with an error that
// wraps common.ErrNotSupported. An endpoint that ignores the query of a
// subresource answers with the object itself. The SDK reads that as an empty
// list, because it does not look at the root and takes a body without any
// element for an empty one.
func knownXML(roots ...string) func(*s3.Options) {
	return func(o *s3.Options) {
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			// After puts it next to the transport, before the SDK decodes.
			return stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("objstoreKnownXML",
				func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
					out, md, err := next.HandleDeserialize(ctx, in)
					resp, ok := out.RawResponse.(*smithyhttp.Response)
					if err != nil || !ok {
						return out, md, err
					}
					body, err := io.ReadAll(io.LimitReader(resp.Body, maxSubresourceSize+1))
					_ = resp.Body.Close()
					resp.Body = io.NopCloser(bytes.NewReader(body))
					switch {
					case err != nil:
						return out, md, err
					case len(body) > maxSubresourceSize:
						return out, md, fmt.Errorf("%w: the endpoint answers with more than %d bytes", common.ErrNotSupported, maxSubresourceSize)
					case resp.StatusCode/100 == 2 && !hasRoot(body, roots):
						return out, md, fmt.Errorf("%w: the endpoint does not answer with a %s document", common.ErrNotSupported, roots[0])
					}
					return out, md, nil
				}), middleware.After)
		})
	}
}

// hasRoot reports whether body is XML whose root element has one of the names in
// roots. The whole name counts: an error document can start with the same words.
func hasRoot(body []byte, roots []string) bool {
	dec := xml.NewDecoder(bytes.NewReader(body))
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			return slices.Contains(roots, tok.Name.Local)
		case xml.CharData:
			if len(bytes.TrimSpace(tok)) > 0 {
				return false
			}
		}
	}
}

// objectTagging returns the tags of an object in the URL query form that
// CreateMultipartUpload takes, or nil when it has none. The objects of a directory
// bucket have no tags, and S3 does not support the query there.
func (s *S3) objectTagging(ctx context.Context, bucket, key *string) (*string, error) {
	if isDirectoryBucket(aws.ToString(bucket)) {
		return nil, nil
	}
	out, err := s.svc.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: bucket, Key: key}, knownXML(taggingRoot))
	if err != nil {
		return nil, fmt.Errorf("s3: read the object tags: %w", objectError(err, aws.ToString(key)))
	}
	if out == nil || len(out.TagSet) == 0 {
		return nil, nil
	}
	tags := make(url.Values, len(out.TagSet))
	for _, tag := range out.TagSet {
		tags.Set(aws.ToString(tag.Key), aws.ToString(tag.Value))
	}
	// Encode writes a space as "+" and a literal plus as %2B; %20 is a space
	// to every decoder.
	return aws.String(strings.ReplaceAll(tags.Encode(), "+", "%20")), nil
}

// hasAnnotations reports whether the object has annotations, which a multipart
// copy would drop. NotImplemented and MethodNotAllowed say nothing about the
// object: a gateway in front of a store that has annotations can give either
// answer. Each is an error that wraps common.ErrNotSupported, as is an answer that
// is not an annotation list. The objects of a directory bucket have no annotations,
// and S3 does not support the query there.
func (s *S3) hasAnnotations(ctx context.Context, bucket, key *string) (bool, error) {
	if isDirectoryBucket(aws.ToString(bucket)) {
		return false, nil
	}
	in := &s3.ListObjectAnnotationsInput{Bucket: bucket, Key: key}
	for {
		out, err := s.svc.ListObjectAnnotations(ctx, in, knownXML(annotationsRoot, annotationsResultRoot))
		switch awsCode(err) {
		case codeNotImplemented, codeMethodNotAllowed:
			return false, fmt.Errorf("%w: the endpoint does not let the object annotations be listed, and a multipart copy would drop them: %w", common.ErrNotSupported, err)
		}
		if err != nil {
			return false, fmt.Errorf("s3: list the object annotations: %w", objectError(err, aws.ToString(key)))
		}
		if out == nil {
			return false, nil
		}
		if len(out.Annotations) > 0 {
			return true, nil
		}
		// A page may be empty and still name a next one.
		if aws.ToString(out.NextContinuationToken) == "" {
			return false, nil
		}
		in.ContinuationToken = out.NextContinuationToken
	}
}

func (s *S3) expiry() time.Duration {
	if s.multipartExpiry > 0 {
		return s.multipartExpiry
	}
	return multipart.DefaultExpiry
}

// InitiateMultipartUpload starts an upload on the service. The metadata is
// applied as PutWithMetadata applies it. The upload names no checksum algorithm,
// so that it can be completed with any of its parts.
func (s *S3) InitiateMultipartUpload(ctx context.Context, key string, metadata *common.Metadata) (string, error) {
	s = s.snapshot()
	if err := multipart.ValidateInitiate(key, metadata); err != nil {
		return "", err
	}
	if err := s.requireBucket(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	input := &s3.CreateMultipartUploadInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}
	if s.storageClass != "" {
		input.StorageClass = types.StorageClass(s.storageClass)
	}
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
	out, err := s.svc.CreateMultipartUpload(ctx, input)
	if err != nil {
		return "", bucketError(err, s.bucket)
	}
	return aws.ToString(out.UploadId), nil
}

// UploadPart stores one part. The body is wrapped with aws.ReadSeekCloser, as
// Put wraps its body, and sent with its declared length.
func (s *S3) UploadPart(ctx context.Context, key, uploadID string, partNumber int, data io.Reader, size int64) (common.PartInfo, error) {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return common.PartInfo{}, err
	}
	if err := multipart.ValidatePartNumber(partNumber); err != nil {
		return common.PartInfo{}, err
	}
	if size < 0 {
		return common.PartInfo{}, fmt.Errorf("%w: negative part size", common.ErrInvalidArgument)
	}
	if size > common.MaxPartSize {
		return common.PartInfo{}, fmt.Errorf("%w: %d bytes, maximum is %d", common.ErrPartTooLarge, size, int64(common.MaxPartSize))
	}
	if uploadID == "" {
		return common.PartInfo{}, fmt.Errorf("%w: empty upload ID", common.ErrUploadNotFound)
	}
	if err := s.requireBucket(); err != nil {
		return common.PartInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return common.PartInfo{}, err
	}

	pn, err := partNumber32(partNumber)
	if err != nil {
		return common.PartInfo{}, err
	}
	body, sized, opts, err := partBody(data, size)
	if err != nil {
		return common.PartInfo{}, err
	}
	if _, ok := body.(*sizedSeeker); ok && isDirectoryBucket(s.bucket) {
		opts = []func(*s3.Options){withoutChecksum, signedPayload}
	}
	out, err := s.svc.UploadPart(ctx, &s3.UploadPartInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		UploadId:      aws.String(uploadID),
		PartNumber:    aws.Int32(pn),
		ContentLength: aws.Int64(size),
		Body:          body,
	}, opts...)
	switch {
	case sized.err != nil:
		return common.PartInfo{}, sized.err
	case sized.mismatch:
		return common.PartInfo{}, errPartSize
	case errors.Is(err, errUnsignedPlain):
		return common.PartInfo{}, errUnsignedPlain
	case err != nil:
		return common.PartInfo{}, uploadError(err, uploadID)
	}
	return common.PartInfo{PartNumber: partNumber, ETag: aws.ToString(out.ETag), Size: size}, nil
}

// CompleteMultipartUpload assembles the listed parts. The order and the
// numbers of the parts are checked here; their entity tags and sizes are
// checked by the service, which refuses the whole request on a mismatch.
//
// An upload older than the multipartExpiry setting is treated as aborted.
func (s *S3) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []common.CompletedPart) error {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	etags := make(map[int]string, len(parts))
	for _, p := range parts {
		etags[p.PartNumber] = p.ETag
	}
	// The sizes are the service's to check, so each part is given the minimum.
	_, err := multipart.CheckComplete(parts, func(n int) (common.PartInfo, bool) {
		return common.PartInfo{PartNumber: n, ETag: etags[n], Size: common.MinPartSize}, true
	})
	if err != nil {
		return err
	}
	if uploadID == "" {
		return fmt.Errorf("%w: empty upload ID", common.ErrUploadNotFound)
	}
	if err := s.requireBucket(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.rejectExpired(ctx, key, uploadID); err != nil {
		return err
	}

	completed := make([]types.CompletedPart, 0, len(parts))
	for _, p := range parts {
		pn, err := partNumber32(p.PartNumber)
		if err != nil {
			return err
		}
		completed = append(completed, types.CompletedPart{
			ETag:       aws.String(p.ETag),
			PartNumber: aws.Int32(pn),
		})
	}
	_, err = s.svc.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(s.bucket),
		Key:             aws.String(key),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	return uploadError(err, uploadID)
}

// rejectExpired returns ErrUploadNotFound for an upload that outlived the
// multipartExpiry setting. It finds the upload by listing, once per
// completion, which UploadPart is spared. An upload the listing does not show
// is left to the service to judge.
func (s *S3) rejectExpired(ctx context.Context, key, uploadID string) error {
	uploads, err := s.ListMultipartUploads(ctx, key)
	if err != nil {
		return err
	}
	for _, u := range uploads {
		if u.Key == key && u.UploadID == uploadID && multipart.Expired(u.Initiated, s.expiry(), time.Now()) {
			return fmt.Errorf("%w: %s expired", common.ErrUploadNotFound, uploadID)
		}
	}
	return nil
}

// AbortMultipartUpload discards an upload and its parts.
func (s *S3) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	s = s.snapshot()
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if uploadID == "" {
		return fmt.Errorf("%w: empty upload ID", common.ErrUploadNotFound)
	}
	if err := s.requireBucket(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := s.svc.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	return uploadError(err, uploadID)
}

// ListMultipartUploads returns the uploads in progress whose key starts with
// prefix, sorted by key and then by initiation time.
func (s *S3) ListMultipartUploads(ctx context.Context, prefix string) ([]common.MultipartUploadInfo, error) {
	s = s.snapshot()
	if prefix != "" {
		if err := common.ValidateKey(prefix); err != nil {
			return nil, err
		}
	}
	if err := s.requireBucket(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	uploads := []common.MultipartUploadInfo{}
	var keyMarker, idMarker *string
	for {
		out, err := s.svc.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{
			Bucket:         aws.String(s.bucket),
			Prefix:         aws.String(prefix),
			KeyMarker:      keyMarker,
			UploadIdMarker: idMarker,
		})
		if err != nil {
			return nil, bucketError(err, s.bucket)
		}
		for _, u := range out.Uploads {
			uploads = append(uploads, common.MultipartUploadInfo{
				Key:       aws.ToString(u.Key),
				UploadID:  aws.ToString(u.UploadId),
				Initiated: aws.ToTime(u.Initiated),
			})
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		keyMarker, idMarker = out.NextKeyMarker, out.NextUploadIdMarker
	}
	sort.SliceStable(uploads, func(i, j int) bool {
		if uploads[i].Key != uploads[j].Key {
			return uploads[i].Key < uploads[j].Key
		}
		return uploads[i].Initiated.Before(uploads[j].Initiated)
	})
	return uploads, nil
}
