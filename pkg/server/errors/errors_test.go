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

package errors

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestTaxonomyMatrix asserts the full sentinel × transport mapping in one
// table — the executable spec for cross-transport error consistency.
func TestTaxonomyMatrix(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		wantHTTP    int
		wantGRPC    codes.Code
		wantJSONRPC int
	}{
		{"key not found", common.ErrKeyNotFound, http.StatusNotFound, codes.NotFound, jsonrpc.CodeNotFound},
		{"wrapped key not found", fmt.Errorf("get %q: %w", "k", common.ErrKeyNotFound), http.StatusNotFound, codes.NotFound, jsonrpc.CodeNotFound},
		{"metadata not found", common.ErrMetadataNotFound, http.StatusNotFound, codes.NotFound, jsonrpc.CodeNotFound},
		{"policy not found", common.ErrPolicyNotFound, http.StatusNotFound, codes.NotFound, jsonrpc.CodeNotFound},
		{"already exists", common.ErrAlreadyExists, http.StatusConflict, codes.AlreadyExists, jsonrpc.CodeAlreadyExists},
		{"invalid argument", common.ErrInvalidArgument, http.StatusBadRequest, codes.InvalidArgument, jsonrpc.CodeInvalidParams},
		{"permission denied", common.ErrPermissionDenied, http.StatusForbidden, codes.PermissionDenied, jsonrpc.CodeForbidden},
		{"unauthenticated", common.ErrUnauthenticated, http.StatusUnauthorized, codes.Unauthenticated, jsonrpc.CodeUnauthenticated},
		{"resource exhausted", common.ErrResourceExhausted, http.StatusTooManyRequests, codes.ResourceExhausted, jsonrpc.CodeRateLimited},
		{"unavailable", common.ErrUnavailable, http.StatusServiceUnavailable, codes.Unavailable, jsonrpc.CodeUnavailable},
		{"not supported", common.ErrNotSupported, http.StatusNotImplemented, codes.Unimplemented, jsonrpc.CodeUnimplemented},
		{"replication not supported", common.ErrReplicationNotSupported, http.StatusNotImplemented, codes.Unimplemented, jsonrpc.CodeUnimplemented},
		{"bucket not empty", common.ErrBucketNotEmpty, http.StatusPreconditionFailed, codes.FailedPrecondition, jsonrpc.CodePreconditionFailed},
		{"bucket not found", common.ErrBucketNotFound, http.StatusNotFound, codes.NotFound, jsonrpc.CodeNotFound},
		{"upload not found", common.ErrUploadNotFound, http.StatusNotFound, codes.NotFound, jsonrpc.CodeNotFound},
		{"bucket exists", common.ErrBucketAlreadyExists, http.StatusConflict, codes.AlreadyExists, jsonrpc.CodeAlreadyExists},
		{"canceled", context.Canceled, 499, codes.Canceled, jsonrpc.CodeInternal},
		{"deadline", context.DeadlineExceeded, http.StatusGatewayTimeout, codes.DeadlineExceeded, jsonrpc.CodeInternal},
		{"unclassified", fmt.Errorf("disk on fire"), http.StatusInternalServerError, codes.Internal, jsonrpc.CodeInternal},
		{"raw fs not exist", fmt.Errorf("open: %w", fs.ErrNotExist), http.StatusNotFound, codes.NotFound, jsonrpc.CodeNotFound},
		// Bare strings no longer classify: producers must wrap sentinels.
		{"string only not found", fmt.Errorf("not found"), http.StatusInternalServerError, codes.Internal, jsonrpc.CodeInternal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotHTTP, msg := HTTPStatus(tt.err)
			if gotHTTP != tt.wantHTTP {
				t.Errorf("HTTPStatus = %d, want %d", gotHTTP, tt.wantHTTP)
			}
			if msg == "" {
				t.Error("HTTPStatus message must not be empty")
			}

			grpcErr := GRPCStatus(tt.err)
			if got := status.Code(grpcErr); got != tt.wantGRPC {
				t.Errorf("GRPCStatus code = %v, want %v", got, tt.wantGRPC)
			}

			gotRPC, rpcMsg := JSONRPCError(tt.err)
			if gotRPC != tt.wantJSONRPC {
				t.Errorf("JSONRPCError code = %d, want %d", gotRPC, tt.wantJSONRPC)
			}
			if rpcMsg == "" {
				t.Error("JSONRPCError message must not be empty")
			}
		})
	}
}

// TestNilError verifies nil-error behavior of all three mappers.
func TestNilError(t *testing.T) {
	if code, _ := HTTPStatus(nil); code != http.StatusOK {
		t.Errorf("HTTPStatus(nil) = %d, want 200", code)
	}
	if err := GRPCStatus(nil); err != nil {
		t.Errorf("GRPCStatus(nil) = %v, want nil", err)
	}
}

// TestHTTPStatus_BodyTooLarge: a body over the limit is 413, also inside the
// error of the reader that met it.
func TestHTTPStatus_BodyTooLarge(t *testing.T) {
	err := fmt.Errorf("%w: %w", ErrPolicyRequestMalformed, &http.MaxBytesError{Limit: 1})
	if code, message := HTTPStatus(err); code != http.StatusRequestEntityTooLarge || message != "request body too large" {
		t.Errorf("HTTPStatus = %d %q, want 413 request body too large", code, message)
	}
}

// TestRefusePolicyBucket: an empty body names no bucket, and a body that cannot
// be decoded in full is refused instead of read as one without a bucket.
func TestRefusePolicyBucket(t *testing.T) {
	for body, want := range map[string]error{
		"":                                  nil,
		" \n":                               nil,
		"null":                              ErrPolicyRequestMalformed,
		" null\n":                           ErrPolicyRequestMalformed,
		"{}":                                nil,
		`{"bucket":""}`:                     nil,
		`{"bucket":null}`:                   nil,
		`{"bucket":"photos"}`:               ErrPolicyNamesBucket,
		`{"bucket":7}`:                      ErrPolicyNamesBucket,
		`{"bucket":"photos","bucket":""}`:   ErrPolicyNamesBucket,
		`{"bucket":"","bucket":"photos"}`:   ErrPolicyNamesBucket,
		`{"bucket":"photos","bucket":null}`: ErrPolicyNamesBucket,
		`{"bucket":`:                        ErrPolicyRequestMalformed,
		`[{"bucket":"photos"}]`:             ErrPolicyRequestMalformed,
		`{}{"bucket":"photos"}`:             ErrPolicyRequestMalformed,
		"bucket=photos":                     ErrPolicyRequestMalformed,
	} {
		if err := RefusePolicyBucket([]byte(body)); !errors.Is(err, want) {
			t.Errorf("RefusePolicyBucket(%q) = %v, want %v", body, err, want)
		}
	}
}

// TestRefusePolicyBucketRequest_RepeatedParameter: a bucket parameter given more
// than once is refused whatever the order and the values, so no value is ignored.
func TestRefusePolicyBucketRequest_RepeatedParameter(t *testing.T) {
	for query, want := range map[string]error{
		"":                      nil,
		"bucket=":               nil,
		"bucket=photos":         ErrPolicyNamesBucket,
		"bucket=&bucket=photos": ErrPolicyNamesBucket,
		"bucket=photos&bucket=": ErrPolicyNamesBucket,
		"bucket=&bucket=":       ErrPolicyNamesBucket,
	} {
		r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/policies?"+query, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if err := RefusePolicyBucketRequest(r); !errors.Is(err, want) {
			t.Errorf("RefusePolicyBucketRequest(%q) = %v, want %v", query, err, want)
		}
	}
}

// TestRefusePolicyBucketRequest_MalformedQuery: a query pair that cannot be
// decoded is refused, since it could name a bucket.
func TestRefusePolicyBucketRequest_MalformedQuery(t *testing.T) {
	for _, query := range []string{"bucket=%zz", "bucket=photos%", "%zz=photos", "bucket=&bucket=%zz", "prefix=a;bucket=photos"} {
		r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "/policies/apply?"+query, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if err := RefusePolicyBucketRequest(r); !errors.Is(err, ErrPolicyQueryMalformed) {
			t.Errorf("RefusePolicyBucketRequest(%q) = %v, want %v", query, err, ErrPolicyQueryMalformed)
		}
	}
}

// endlessSpaces is a body without an end. It counts the bytes that were read.
type endlessSpaces struct{ read int }

func (e *endlessSpaces) Read(p []byte) (int, error) {
	if e.read > 4*maxPolicyRequestBody {
		return 0, errors.New("read past every limit")
	}
	for i := range p {
		p[i] = ' '
	}
	e.read += len(p)
	return len(p), nil
}

// TestRefusePolicyBucketRequest_BodyLimit: the body is read up to a limit of
// this package, and up to a lower one that the caller has set.
func TestRefusePolicyBucketRequest_BodyLimit(t *testing.T) {
	for _, tc := range []struct{ callerLimit, want int64 }{
		{0, maxPolicyRequestBody},
		{64, 64},
		{2 * maxPolicyRequestBody, maxPolicyRequestBody},
	} {
		body := &endlessSpaces{}
		r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "/policies/apply", body)
		if err != nil {
			t.Fatal(err)
		}
		if tc.callerLimit > 0 {
			r.Body = http.MaxBytesReader(nil, r.Body, tc.callerLimit)
		}
		err = RefusePolicyBucketRequest(r)
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) || tooLarge.Limit != tc.want {
			t.Errorf("caller limit %d: error %v, want a limit of %d", tc.callerLimit, err, tc.want)
		}
		if body.read > 2*maxPolicyRequestBody {
			t.Errorf("caller limit %d: %d bytes were read", tc.callerLimit, body.read)
		}
	}
}
