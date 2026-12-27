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

// Package errors maps the canonical error taxonomy (common.Classify) to each
// transport's wire representation: HTTP status codes, gRPC status codes, and
// JSON-RPC error codes. Keeping the full matrix in one place guarantees that
// every transport reports the same class of failure for the same error.
package errors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrPolicyNamesBucket refuses a lifecycle policy request that names a bucket.
// The policy calls reach only the store the server is bound to: a bucket that
// is dropped would put the rule on the objects of another store.
var ErrPolicyNamesBucket = fmt.Errorf("%w: a lifecycle policy request cannot name a bucket", common.ErrInvalidArgument)

// ErrPolicyRequestMalformed refuses a lifecycle policy request whose body is
// not one JSON object.
var ErrPolicyRequestMalformed = fmt.Errorf("%w: the body of a lifecycle policy request must be one JSON object", common.ErrInvalidArgument)

// ErrPolicyQueryMalformed refuses a lifecycle policy request whose query cannot
// be decoded: the part that is lost could name a bucket.
var ErrPolicyQueryMalformed = fmt.Errorf("%w: the query of a lifecycle policy request cannot be decoded", common.ErrInvalidArgument)

// maxPolicyRequestBody is the largest body of a lifecycle policy request that
// is read, 1 MiB, also when the server sets no limit or a higher one.
const maxPolicyRequestBody = 1 << 20

// RefusePolicyBucket returns ErrPolicyNamesBucket when the JSON object of a
// lifecycle policy request names a bucket, or has more than one bucket entry. A
// single null or empty name names none. An empty body is accepted. Any other body that is not one JSON object, null among
// them, is refused with ErrPolicyRequestMalformed.
func RefusePolicyBucket(body []byte) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var request *struct {
		Bucket policyBucket `json:"bucket"`
	}
	// A null body decodes without an error and leaves the pointer nil.
	if err := json.Unmarshal(body, &request); err != nil || request == nil {
		return ErrPolicyRequestMalformed
	}
	if request.Bucket.refused {
		return ErrPolicyNamesBucket
	}
	return nil
}

// policyBucket is the bucket entry of a policy request. encoding/json decodes
// each entry of a repeated name in turn, so a later one hides none before it.
type policyBucket struct {
	seen, refused bool
}

// UnmarshalJSON implements json.Unmarshaler.
func (b *policyBucket) UnmarshalJSON(data []byte) error {
	var name any
	if err := json.Unmarshal(data, &name); err != nil {
		return err
	}
	b.refused = b.seen || RefusePolicyBucketName(name) != nil
	b.seen = true
	return nil
}

// RefusePolicyBucketName is RefusePolicyBucket for a decoded bucket value.
func RefusePolicyBucketName(bucket any) error {
	if bucket != nil && bucket != "" {
		return ErrPolicyNamesBucket
	}
	return nil
}

// RefusePolicyBucketRequest is RefusePolicyBucket for an HTTP request, which can
// name the bucket in its query or, unless it is a GET, in its body. A query that
// cannot be decoded is refused with ErrPolicyQueryMalformed. A body over
// maxPolicyRequestBody, or over a lower limit the caller has set with
// http.MaxBytesReader, gives an *http.MaxBytesError. An accepted body can be
// read again.
func RefusePolicyBucketRequest(r *http.Request) error {
	// r.URL.Query() would drop a pair it cannot decode.
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ErrPolicyQueryMalformed
	}
	// A repeated parameter is refused whatever its values are.
	if len(query["bucket"]) > 1 {
		return ErrPolicyNamesBucket
	}
	if err := RefusePolicyBucketName(query.Get("bucket")); err != nil {
		return err
	}
	if r.Method == http.MethodGet || r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxPolicyRequestBody))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPolicyRequestMalformed, err)
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{bytes.NewReader(body), r.Body}
	return RefusePolicyBucket(body)
}

// invalidArgumentMessage returns the client-safe message of an invalid
// argument. The fixed text of the policy refusals is given in full, so the
// caller learns what to change; it holds no detail of the server.
func invalidArgumentMessage(err error) string {
	for _, known := range []error{ErrPolicyNamesBucket, ErrPolicyRequestMalformed, ErrPolicyQueryMalformed, common.ErrProviderOnlyPolicy} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return common.SanitizeErrorMessage(err)
}

// HTTPStatus returns the HTTP status code and a sanitized client-safe message
// for an error. Used by the REST and QUIC transports.
func HTTPStatus(err error) (int, string) {
	if err == nil {
		return http.StatusOK, ""
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, "request body too large"
	}
	switch common.Classify(err) {
	case common.CodeNotFound:
		return http.StatusNotFound, "object not found"
	case common.CodeAlreadyExists:
		return http.StatusConflict, "already exists"
	case common.CodeInvalidArgument:
		return http.StatusBadRequest, invalidArgumentMessage(err)
	case common.CodePermissionDenied:
		return http.StatusForbidden, "forbidden"
	case common.CodeUnauthenticated:
		return http.StatusUnauthorized, "unauthorized"
	case common.CodeResourceExhausted:
		return http.StatusTooManyRequests, "rate limit exceeded"
	case common.CodeUnavailable:
		return http.StatusServiceUnavailable, "service unavailable"
	case common.CodeCanceled:
		// 499 Client Closed Request (nginx convention).
		return 499, "request canceled"
	case common.CodeDeadlineExceeded:
		return http.StatusGatewayTimeout, "deadline exceeded"
	case common.CodeUnimplemented:
		return http.StatusNotImplemented, "not implemented"
	case common.CodeFailedPrecondition:
		return http.StatusPreconditionFailed, "precondition failed"
	default:
		return http.StatusInternalServerError, common.SanitizeErrorMessage(err)
	}
}

// GRPCStatus returns a gRPC status error for an error. Used by the gRPC
// transport.
func GRPCStatus(err error) error {
	if err == nil {
		return nil
	}
	switch common.Classify(err) {
	case common.CodeNotFound:
		return status.Error(codes.NotFound, "object not found")
	case common.CodeAlreadyExists:
		return status.Error(codes.AlreadyExists, "already exists")
	case common.CodeInvalidArgument:
		return status.Error(codes.InvalidArgument, invalidArgumentMessage(err))
	case common.CodePermissionDenied:
		return status.Error(codes.PermissionDenied, "permission denied")
	case common.CodeUnauthenticated:
		return status.Error(codes.Unauthenticated, "unauthenticated")
	case common.CodeResourceExhausted:
		return status.Error(codes.ResourceExhausted, "rate limit exceeded")
	case common.CodeUnavailable:
		return status.Error(codes.Unavailable, "service unavailable")
	case common.CodeCanceled:
		return status.Error(codes.Canceled, "request canceled")
	case common.CodeDeadlineExceeded:
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	case common.CodeUnimplemented:
		return status.Error(codes.Unimplemented, "not implemented")
	case common.CodeFailedPrecondition:
		return status.Error(codes.FailedPrecondition, "precondition failed")
	default:
		return status.Error(codes.Internal, common.SanitizeErrorMessage(err))
	}
}

// JSONRPCError returns the JSON-RPC error code and a sanitized client-safe
// message for an error. Used by the unix-socket and MCP transports.
func JSONRPCError(err error) (int, string) {
	if err == nil {
		return jsonrpc.CodeInternal, ""
	}
	switch common.Classify(err) {
	case common.CodeNotFound:
		return jsonrpc.CodeNotFound, "object not found"
	case common.CodeAlreadyExists:
		return jsonrpc.CodeAlreadyExists, "already exists"
	case common.CodeInvalidArgument:
		return jsonrpc.CodeInvalidParams, invalidArgumentMessage(err)
	case common.CodePermissionDenied:
		return jsonrpc.CodeForbidden, "forbidden"
	case common.CodeUnauthenticated:
		return jsonrpc.CodeUnauthenticated, "unauthenticated"
	case common.CodeResourceExhausted:
		return jsonrpc.CodeRateLimited, "rate limit exceeded"
	case common.CodeUnavailable:
		return jsonrpc.CodeUnavailable, "service unavailable"
	case common.CodeCanceled:
		return jsonrpc.CodeInternal, "request canceled"
	case common.CodeDeadlineExceeded:
		return jsonrpc.CodeInternal, "deadline exceeded"
	case common.CodeUnimplemented:
		return jsonrpc.CodeUnimplemented, "not implemented"
	case common.CodeFailedPrecondition:
		return jsonrpc.CodePreconditionFailed, "precondition failed"
	default:
		return jsonrpc.CodeInternal, common.SanitizeErrorMessage(err)
	}
}
