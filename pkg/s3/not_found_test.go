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
	"net/http"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// sdkFailure builds the error the v1 SDK returns for a failed request: a
// RequestFailure carrying the service code and the HTTP status.
func sdkFailure(code string, status int) error {
	var cause error = &smithy.GenericAPIError{Code: code, Message: code}
	if code == "" {
		cause = errors.New("response with no error code")
	}
	return &smithy.OperationError{
		ServiceID:     "S3",
		OperationName: "Test",
		Err: &awshttp.ResponseError{
			ResponseError: &smithyhttp.ResponseError{
				Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
				Err:      cause,
			},
			RequestID: "req-id",
		},
	}
}

// typedFailure wraps one of the SDK's modelled errors the way the client
// returns it.
func typedFailure(err error, status int) error {
	return &smithy.OperationError{
		ServiceID:     "S3",
		OperationName: "Test",
		Err: &awshttp.ResponseError{
			ResponseError: &smithyhttp.ResponseError{
				Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
				Err:      err,
			},
			RequestID: "req-id",
		},
	}
}

// assertKeyNotFound checks err wraps common.ErrKeyNotFound and still reaches
// the SDK error through errors.As.
func assertKeyNotFound(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, common.ErrKeyNotFound) {
		t.Fatalf("expected common.ErrKeyNotFound, got %v", err)
	}
	var ae smithy.APIError
	var re *awshttp.ResponseError
	if !errors.As(err, &ae) && !errors.As(err, &re) {
		t.Fatalf("expected the SDK error in the chain, got %v", err)
	}
}

func TestS3_NotFound_MapsToErrKeyNotFound(t *testing.T) {
	ctx := context.Background()
	missingGet := map[string]error{
		"NoSuchKey":       sdkFailure(codeNoSuchKey, http.StatusNotFound),
		"NoSuchKey plain": awsErr(codeNoSuchKey),
		"NoSuchKey typed": typedFailure(&types.NoSuchKey{Message: aws.String("missing")}, http.StatusNotFound),
	}
	missingHead := map[string]error{
		"NotFound":       sdkFailure(codeNotFound, http.StatusNotFound),
		"NotFound typed": typedFailure(&types.NotFound{}, http.StatusNotFound),
		"no code 404":    sdkFailure("", http.StatusNotFound),
	}

	for name, sdkErr := range missingGet {
		t.Run("Get/"+name, func(t *testing.T) {
			s := &S3{svc: &mockS3Client{getObjectError: sdkErr}, bucket: "b"}
			_, err := s.Get("missing")
			assertKeyNotFound(t, err)
		})
		t.Run("GetWithContext/"+name, func(t *testing.T) {
			s := &S3{svc: &mockS3Client{getObjectError: sdkErr}, bucket: "b"}
			_, err := s.GetWithContext(ctx, "missing")
			assertKeyNotFound(t, err)
		})
		t.Run("UpdateMetadata/"+name, func(t *testing.T) {
			s := &S3{svc: &mockS3Client{copyObjectError: sdkErr}, bucket: "b"}
			err := s.UpdateMetadata(ctx, "missing", &common.Metadata{ContentType: "text/plain"})
			assertKeyNotFound(t, err)
		})
	}
	for name, sdkErr := range missingHead {
		t.Run("GetMetadata/"+name, func(t *testing.T) {
			s := &S3{svc: &mockS3Client{headObjectError: sdkErr}, bucket: "b"}
			_, err := s.GetMetadata(ctx, "missing")
			assertKeyNotFound(t, err)
		})
		t.Run("UpdateMetadata/"+name, func(t *testing.T) {
			s := &S3{svc: &mockS3Client{copyObjectError: sdkErr}, bucket: "b"}
			err := s.UpdateMetadata(ctx, "missing", nil)
			assertKeyNotFound(t, err)
		})
		t.Run("Exists/"+name, func(t *testing.T) {
			s := &S3{svc: &mockS3Client{headObjectError: sdkErr}, bucket: "b"}
			exists, err := s.Exists(ctx, "missing")
			if err != nil || exists {
				t.Fatalf("expected false, nil; got %v, %v", exists, err)
			}
		})
	}
}

func TestS3_AccessDenied_IsNotKeyNotFound(t *testing.T) {
	ctx := context.Background()
	denied := sdkFailure("AccessDenied", http.StatusForbidden)
	mock := &mockS3Client{getObjectError: denied, headObjectError: denied, copyObjectError: denied}
	s := &S3{svc: mock, bucket: "b"}

	_, getErr := s.Get("k")
	_, getCtxErr := s.GetWithContext(ctx, "k")
	_, metaErr := s.GetMetadata(ctx, "k")
	updErr := s.UpdateMetadata(ctx, "k", nil)
	for name, err := range map[string]error{
		"Get": getErr, "GetWithContext": getCtxErr, "GetMetadata": metaErr, "UpdateMetadata": updErr,
	} {
		if err == nil || errors.Is(err, common.ErrKeyNotFound) {
			t.Errorf("%s: expected AccessDenied, not ErrKeyNotFound; got %v", name, err)
		}
		if !errors.Is(err, denied) {
			t.Errorf("%s: expected the SDK error unchanged, got %v", name, err)
		}
	}

	exists, err := s.Exists(ctx, "k")
	if exists || !errors.Is(err, denied) {
		t.Fatalf("Exists: expected false and the AccessDenied error, got %v, %v", exists, err)
	}
}

func TestS3_NoSuchBucket_IsBucketNotFound(t *testing.T) {
	ctx := context.Background()
	noBucket := sdkFailure(codeNoSuchBucket, http.StatusNotFound)
	s := &S3{svc: &mockS3Client{getObjectError: noBucket, copyObjectError: noBucket}, bucket: "b"}

	_, getErr := s.Get("k")
	_, getCtxErr := s.GetWithContext(ctx, "k")
	updErr := s.UpdateMetadata(ctx, "k", nil)
	for name, err := range map[string]error{
		"Get": getErr, "GetWithContext": getCtxErr, "UpdateMetadata": updErr,
	} {
		if !errors.Is(err, common.ErrBucketNotFound) {
			t.Errorf("%s: expected ErrBucketNotFound, got %v", name, err)
		}
		if errors.Is(err, common.ErrKeyNotFound) {
			t.Errorf("%s: a missing bucket must not read as ErrKeyNotFound: %v", name, err)
		}
		if !errors.Is(err, noBucket) {
			t.Errorf("%s: expected the SDK error in the chain, got %v", name, err)
		}
	}
}

// The HEAD on the object answers the same 404 for a missing bucket, so
// UpdateMetadata looks the bucket up.
func TestS3_UpdateMetadata_MissingBucket(t *testing.T) {
	for _, code := range []string{codeNotFound, codeNoSuchBucket, ""} {
		t.Run(code, func(t *testing.T) {
			noBucket := sdkFailure(code, http.StatusNotFound)
			mock := &mockS3Client{
				headObjectError: sdkFailure(codeNotFound, http.StatusNotFound),
				headBucketError: noBucket,
			}
			s := &S3{svc: mock, bucket: "b"}
			err := s.UpdateMetadata(context.Background(), "k", nil)
			if !errors.Is(err, common.ErrBucketNotFound) {
				t.Errorf("err = %v, want ErrBucketNotFound", err)
			}
			if errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("a missing bucket must not read as ErrKeyNotFound: %v", err)
			}
			if !errors.Is(err, noBucket) {
				t.Errorf("err = %v, want the SDK error in the chain", err)
			}
			if mock.copyObjectInput != nil {
				t.Error("copy sent to a missing bucket")
			}
		})
	}
}

// The encrypted storage tells a missing bucket from a missing key as well, and
// refuses an invalid key before any request.
func TestS3_EncryptedUpdateMetadata_NotFound(t *testing.T) {
	ctx, missing := context.Background(), sdkFailure(codeNotFound, http.StatusNotFound)
	for name, metadata := range map[string]*common.Metadata{"nil": nil, "metadata": {ContentType: "text/plain"}} {
		t.Run(name, func(t *testing.T) {
			mock := &mockS3Client{headObjectError: missing, headBucketError: missing}
			st := common.NewEncryptedStorage(&S3{svc: mock, bucket: "b"}, keyFactory("key"))
			if err := st.UpdateMetadata(ctx, "k", metadata); !errors.Is(err, common.ErrBucketNotFound) || errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("missing bucket: err = %v, want only ErrBucketNotFound", err)
			}
			mock.headBucketError = nil
			assertKeyNotFound(t, st.UpdateMetadata(ctx, "k", metadata))
			mock.headObjectError = nil
			if err := st.UpdateMetadata(ctx, "../k", metadata); err == nil || mock.copyObjectInput != nil {
				t.Errorf("invalid key: err = %v, copied = %v, want an error and no copy", err, mock.copyObjectInput != nil)
			}
		})
	}
}

// A 404 for the object says nothing about the key until the bucket is known to
// exist, so a bucket lookup that fails is the error of the update.
func TestS3_UpdateMetadata_BucketLookupFails(t *testing.T) {
	for name, failure := range map[string]error{
		"denied":   sdkFailure("Forbidden", http.StatusForbidden),
		"canceled": &smithy.CanceledError{Err: context.Canceled},
		"timeout":  context.DeadlineExceeded,
		"server":   sdkFailure("InternalError", http.StatusInternalServerError),
	} {
		t.Run(name, func(t *testing.T) {
			mock := &mockS3Client{
				headObjectError: sdkFailure(codeNotFound, http.StatusNotFound),
				headBucketError: failure,
			}
			s := &S3{svc: mock, bucket: "b"}
			err := s.UpdateMetadata(context.Background(), "k", nil)
			if !errors.Is(err, failure) {
				t.Errorf("err = %v, want the failure of the bucket lookup", err)
			}
			if errors.Is(err, common.ErrKeyNotFound) || errors.Is(err, common.ErrBucketNotFound) {
				t.Errorf("err = %v, want neither a missing key nor a missing bucket", err)
			}
			if mock.copyObjectInput != nil {
				t.Error("copy sent after a failed lookup")
			}
		})
	}
}

// A bucket that exists makes the 404 of the object a missing key.
func TestS3_UpdateMetadata_MissingKeyInBucket(t *testing.T) {
	s := &S3{svc: &mockS3Client{headObjectError: sdkFailure("", http.StatusNotFound)}, bucket: "b"}
	assertKeyNotFound(t, s.UpdateMetadata(context.Background(), "k", nil))
}

func TestS3_OtherCoded404_IsNotKeyNotFound(t *testing.T) {
	ctx := context.Background()
	other := sdkFailure("SomeOtherCode", http.StatusNotFound)
	s := &S3{svc: &mockS3Client{getObjectError: other, headObjectError: other, copyObjectError: other}, bucket: "b"}

	_, getErr := s.Get("k")
	_, metaErr := s.GetMetadata(ctx, "k")
	updErr := s.UpdateMetadata(ctx, "k", nil)
	for name, err := range map[string]error{"Get": getErr, "GetMetadata": metaErr, "UpdateMetadata": updErr} {
		if errors.Is(err, common.ErrKeyNotFound) || errors.Is(err, common.ErrBucketNotFound) {
			t.Errorf("%s: expected the raw SDK error, got %v", name, err)
		}
		if !errors.Is(err, other) {
			t.Errorf("%s: expected the SDK error unchanged, got %v", name, err)
		}
	}
	if exists, err := s.Exists(ctx, "k"); exists || !errors.Is(err, other) {
		t.Fatalf("Exists: expected false and the SDK error, got %v, %v", exists, err)
	}
}
