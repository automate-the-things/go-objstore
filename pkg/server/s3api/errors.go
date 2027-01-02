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

package s3api

import (
	"encoding/xml"
	"errors"
	"net/http"
	"strconv"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/middleware"
	"github.com/jeremyhahn/go-objstore/pkg/server/s3api/sigv4"
)

// apiError is an error as S3 reports it. The message is fixed text: it never
// holds what a backend or a key resolver said.
type apiError struct {
	code    string
	status  int
	message string
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

// codeInvalidRequest is the S3 code of a request that breaks a rule which has
// no code of its own.
const codeInvalidRequest = "InvalidRequest"

var (
	errAccessDenied = &apiError{"AccessDenied", http.StatusForbidden, "Access denied."}
	errBadDigest    = &apiError{"BadDigest", http.StatusBadRequest,
		"The checksum of the request does not match the body."}
	errInternal = &apiError{"InternalError", http.StatusInternalServerError,
		"The server encountered an internal error."}
	errEntityTooLarge = &apiError{"EntityTooLarge", http.StatusBadRequest,
		"The object is larger than the maximum size, or than its stated length."}
	errInvalidArgument = &apiError{"InvalidArgument", http.StatusBadRequest, "A request argument is not valid."}
	errInvalidChecksum = &apiError{codeInvalidRequest, http.StatusBadRequest,
		"The checksum of the request is missing or not valid, or there is more than one."}
	errInvalidLocation = &apiError{"InvalidLocationConstraint", http.StatusBadRequest,
		"The location constraint is not the region of this server."}
	errInvalidRange = &apiError{"InvalidRange", http.StatusRequestedRangeNotSatisfiable,
		"The requested range is outside the object."}
	errMalformedXML = &apiError{"MalformedXML", http.StatusBadRequest,
		"The XML in the request is not well formed or not of the expected form."}
	errMetadataTooLarge = &apiError{"MetadataTooLarge", http.StatusBadRequest,
		"The metadata headers are larger than the maximum size."}
	errMethodNotAllowed = &apiError{"MethodNotAllowed", http.StatusMethodNotAllowed,
		"The method is not allowed on this resource."}
	errMissingContentLength = &apiError{"MissingContentLength", http.StatusLengthRequired,
		"The length of the body is not stated."}
	errNotImplemented = &apiError{"NotImplemented", http.StatusNotImplemented,
		"The request needs a function that this server does not implement."}
	errObjectChanged = &apiError{"ServiceUnavailable", http.StatusServiceUnavailable,
		"The object changed while it was read. Try again."}
	errPreconditionFailed = &apiError{"PreconditionFailed", http.StatusPreconditionFailed,
		"A precondition of the request did not hold."}

	errRepeatedParameter = &apiError{"InvalidArgument", http.StatusBadRequest,
		"A query parameter is given more than once."}

	errMalformedHeaderAuth = &apiError{"AuthorizationHeaderMalformed", http.StatusBadRequest,
		"The Authorization header is malformed, or its scope is not valid for this server."}
	errMalformedQueryAuth = &apiError{"AuthorizationQueryParametersError", http.StatusBadRequest,
		"The authentication query parameters are malformed, or their scope is not valid for this server."}
	errInsecurePayload = &apiError{codeInvalidRequest, http.StatusBadRequest,
		"An unsigned payload is only accepted over TLS."}
)

// errorTable maps an error to what S3 reports for it. The first match counts,
// so a sentinel that wraps another one stands before it.
var errorTable = []struct {
	target error
	api    *apiError
}{
	// Authentication and payload verification.
	{sigv4.ErrMisconfigured, errInternal},
	{sigv4.ErrMissingAuthentication, errAccessDenied},
	{sigv4.ErrAmbiguousAuthentication, &apiError{"InvalidArgument", http.StatusBadRequest,
		"Only one authentication mechanism is allowed, and each of its parameters once."}},
	{sigv4.ErrNotImplemented, &apiError{"NotImplemented", http.StatusNotImplemented,
		"Signature Version 4A is not implemented."}},
	{sigv4.ErrSessionToken, &apiError{"InvalidToken", http.StatusBadRequest, "Session tokens are not supported."}},
	{sigv4.ErrRequestTimeTooSkewed, &apiError{"RequestTimeTooSkewed", http.StatusForbidden,
		"The difference between the request time and the server's time is too large."}},
	{sigv4.ErrRequestExpired, &apiError{"AccessDenied", http.StatusForbidden, "The request has expired."}},
	{sigv4.ErrUnsignedHeader, &apiError{"AccessDenied", http.StatusForbidden,
		"A header of the request that must be signed is not signed."}},
	{sigv4.ErrUnknownAccessKey, &apiError{"InvalidAccessKeyId", http.StatusForbidden,
		"The access key ID does not exist."}},
	{sigv4.ErrSignatureMismatch, &apiError{"SignatureDoesNotMatch", http.StatusForbidden,
		"The calculated signature does not match the signature of the request."}},
	{sigv4.ErrInvalidPayloadMode, &apiError{codeInvalidRequest, http.StatusBadRequest,
		"The x-amz-content-sha256 header is missing or not valid."}},
	{sigv4.ErrInsecurePayload, errInsecurePayload},
	{sigv4.ErrPayloadMismatch, &apiError{"XAmzContentSHA256Mismatch", http.StatusBadRequest,
		"The x-amz-content-sha256 value does not match the body."}},
	{sigv4.ErrIncompleteBody, &apiError{"IncompleteBody", http.StatusBadRequest,
		"The body is shorter than the stated length."}},
	{sigv4.ErrMissingDecodedLength, &apiError{"MissingContentLength", http.StatusLengthRequired,
		"The x-amz-decoded-content-length header is missing or not valid."}},
	{sigv4.ErrMalformedChunk, &apiError{codeInvalidRequest, http.StatusBadRequest,
		"The chunked body is malformed."}},
	{sigv4.ErrMalformedTrailer, &apiError{"MalformedTrailerError", http.StatusBadRequest,
		"The trailer is malformed or differs from the declared one."}},

	// Buckets. The two settings errors wrap ErrInvalidArgument, but the
	// client cannot correct them.
	{common.ErrBucketRootNotSet, errInternal},
	{common.ErrProjectNotSet, errInternal},
	{common.ErrBucketNotFound, &apiError{"NoSuchBucket", http.StatusNotFound, "The bucket does not exist."}},
	{common.ErrBucketAlreadyExists, &apiError{"BucketAlreadyOwnedByYou", http.StatusConflict,
		"The bucket already exists."}},
	{common.ErrBucketNotEmpty, &apiError{"BucketNotEmpty", http.StatusConflict, "The bucket is not empty."}},
	{common.ErrInvalidBucketName, &apiError{"InvalidBucketName", http.StatusBadRequest,
		"The bucket name is not valid."}},

	// Objects and uploads.
	{common.ErrKeyNotFound, errNoSuchKey},
	{common.ErrMetadataNotFound, errNoSuchKey},
	{common.ErrUploadNotFound, &apiError{"NoSuchUpload", http.StatusNotFound, "The upload does not exist."}},
	{common.ErrPartTooSmall, &apiError{"EntityTooSmall", http.StatusBadRequest,
		"A part other than the last is smaller than the minimum size."}},
	{common.ErrInvalidPartOrder, &apiError{"InvalidPartOrder", http.StatusBadRequest,
		"The parts are not in ascending order."}},
	{common.ErrPartMismatch, &apiError{"InvalidPart", http.StatusBadRequest,
		"A part was not found, or its entity tag does not match."}},
	{common.ErrAlreadyExists, errPreconditionFailed}, // a lost conditional put
	{common.ErrPartTooLarge, errEntityTooLarge},      // wraps ErrInvalidArgument
	{common.ErrInvalidArgument, errInvalidArgument},
	{common.ErrNotSupported, errNotImplemented},
}

var errNoSuchKey = &apiError{"NoSuchKey", http.StatusNotFound, "The key does not exist."}

// errWeakChecksum refuses a digest that is never accepted. name is fixed text,
// not what the request holds.
func errWeakChecksum(name string) *apiError {
	return &apiError{codeInvalidRequest, http.StatusBadRequest,
		name + " is not accepted. The accepted checksum algorithms are CRC32, CRC32C, CRC64NVME and SHA256."}
}

// toAPIError returns what S3 reports for err. An error it does not know is an
// internal error.
func toAPIError(r *http.Request, err error) *apiError {
	var api *apiError
	if errors.As(err, &api) {
		return api
	}
	if errors.Is(err, sigv4.ErrMalformedAuthentication) || errors.Is(err, sigv4.ErrInvalidScope) {
		if r.Header.Get("Authorization") == "" {
			return errMalformedQueryAuth
		}
		return errMalformedHeaderAuth
	}
	for _, entry := range errorTable {
		if errors.Is(err, entry.target) {
			return entry.api
		}
	}
	return errInternal
}

type errorBody struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	Resource  string   `xml:"Resource"`
	RequestID string   `xml:"RequestId"`
}

func errorField(err error) adapters.Field {
	return adapters.Field{Key: "error", Value: err.Error()}
}

// reportError returns what S3 reports for err, and logs the cause of an
// internal error, which the client does not see.
func (h *Handler) reportError(r *http.Request, err error, fields ...adapters.Field) *apiError {
	api := toAPIError(r, err)
	if api == errInternal {
		h.logger.Error(r.Context(), "s3api: request failed", append([]adapters.Field{
			{Key: "method", Value: r.Method},
			{Key: "path", Value: r.URL.Path},
			{Key: "request_id", Value: middleware.GetRequestIDFromContext(r.Context())},
			errorField(err),
		}, fields...)...)
	}
	return api
}

// writeError answers a request that failed before anything was written.
func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	api := h.reportError(r, err)
	if r.Method == http.MethodHead {
		w.WriteHeader(api.status)
		return
	}
	h.writeXML(w, r, api.status, errorBody{
		Code:      api.code,
		Message:   api.message,
		Resource:  r.URL.Path,
		RequestID: middleware.GetRequestIDFromContext(r.Context()),
	})
}

func (h *Handler) writeXML(w http.ResponseWriter, r *http.Request, status int, body any) {
	data, err := xml.Marshal(body)
	if err != nil {
		h.logger.Error(r.Context(), "s3api: encode response", errorField(err))
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	data = append([]byte(xml.Header), data...)
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	// A failed write means the client is gone; there is nobody to tell.
	_, _ = w.Write(data)
}
