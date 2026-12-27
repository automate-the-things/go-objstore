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
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Extended mock to support context methods
func (m *mockS3Client) PutObject(ctx context.Context, input *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if m.putObjectError != nil {
		return nil, m.putObjectError
	}
	return m.putObjectOutput, nil
}

func (m *mockS3Client) GetObject(ctx context.Context, input *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if m.getObjectError != nil {
		return nil, m.getObjectError
	}
	return m.getObjectOutput, nil
}

func (m *mockS3Client) DeleteObject(ctx context.Context, input *s3.DeleteObjectInput, opts ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	if m.deleteObjectError != nil {
		return nil, m.deleteObjectError
	}
	return m.deleteObjectOutput, nil
}

func (m *mockS3Client) HeadObject(ctx context.Context, input *s3.HeadObjectInput, opts ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	if m.headObjectError != nil {
		return nil, m.headObjectError
	}
	if m.headObjectOutput == nil {
		return &s3.HeadObjectOutput{ETag: aws.String(`"src"`)}, nil
	}
	return m.headObjectOutput, nil
}

func (m *mockS3Client) CopyObject(ctx context.Context, input *s3.CopyObjectInput, opts ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	m.copyObjectInput = input
	if m.copyObjectError != nil {
		return nil, m.copyObjectError
	}
	return m.copyObjectOutput, nil
}

func (m *mockS3Client) ListObjectsV2(ctx context.Context, input *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	if m.listObjectsV2Error != nil {
		return nil, m.listObjectsV2Error
	}
	if len(m.listObjectsV2Outputs) > 0 {
		output := m.listObjectsV2Outputs[m.listObjectsV2Calls]
		m.listObjectsV2Calls++
		return output, nil
	}
	return m.listObjectsV2Output, nil
}

// TestS3_PutWithContext tests the context-aware Put method
func TestS3_PutWithContext(t *testing.T) {
	mockS3 := &mockS3Client{
		putObjectOutput: &s3.PutObjectOutput{},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	err := s.PutWithContext(ctx, "key", bytes.NewReader([]byte("data")))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestS3_PutWithContext_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		putObjectError: errors.New("upload error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	err := s.PutWithContext(ctx, "key", bytes.NewReader([]byte("data")))
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestS3_PutWithMetadata tests storing objects with metadata
func TestS3_PutWithMetadata(t *testing.T) {
	mockS3 := &mockS3Client{
		putObjectOutput: &s3.PutObjectOutput{},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	metadata := &common.Metadata{
		ContentType:     "application/json",
		ContentEncoding: "gzip",
		Custom: map[string]string{
			"author":  "test",
			"version": "1.0",
		},
	}

	err := s.PutWithMetadata(ctx, "key", bytes.NewReader([]byte("data")), metadata)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestS3_PutWithMetadata_NilMetadata(t *testing.T) {
	mockS3 := &mockS3Client{
		putObjectOutput: &s3.PutObjectOutput{},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	err := s.PutWithMetadata(ctx, "key", bytes.NewReader([]byte("data")), nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestS3_PutWithMetadata_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		putObjectError: errors.New("upload error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	metadata := &common.Metadata{
		ContentType: "text/plain",
	}

	err := s.PutWithMetadata(ctx, "key", bytes.NewReader([]byte("data")), metadata)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestS3_GetWithContext tests context-aware Get
func TestS3_GetWithContext(t *testing.T) {
	mockS3 := &mockS3Client{
		getObjectOutput: &s3.GetObjectOutput{
			Body: io.NopCloser(bytes.NewReader([]byte("data"))),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	r, err := s.GetWithContext(ctx, "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	defer r.Close()

	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("error reading data: %v", err)
	}

	if string(data) != "data" {
		t.Fatalf("expected %s, got %s", "data", string(data))
	}
}

func TestS3_GetWithContext_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		getObjectError: errors.New("get error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := s.GetWithContext(ctx, "key")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestS3_GetMetadata tests metadata retrieval
func TestS3_GetMetadata(t *testing.T) {
	now := time.Now()
	mockS3 := &mockS3Client{
		headObjectOutput: &s3.HeadObjectOutput{
			ContentLength:   aws.Int64(1024),
			LastModified:    &now,
			ETag:            aws.String("abc123"),
			ContentType:     aws.String("application/json"),
			ContentEncoding: aws.String("gzip"),
			Metadata: map[string]string{
				"author":  "test",
				"version": "1.0",
			},
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	metadata, err := s.GetMetadata(ctx, "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if metadata.Size != 1024 {
		t.Errorf("expected size 1024, got %d", metadata.Size)
	}
	if metadata.ETag != "abc123" {
		t.Errorf("expected ETag abc123, got %s", metadata.ETag)
	}
	if metadata.ContentType != "application/json" {
		t.Errorf("expected ContentType application/json, got %s", metadata.ContentType)
	}
	if metadata.ContentEncoding != "gzip" {
		t.Errorf("expected ContentEncoding gzip, got %s", metadata.ContentEncoding)
	}
	if metadata.Custom["author"] != "test" {
		t.Errorf("expected author test, got %s", metadata.Custom["author"])
	}
}

func TestS3_GetMetadata_MinimalFields(t *testing.T) {
	now := time.Now()
	mockS3 := &mockS3Client{
		headObjectOutput: &s3.HeadObjectOutput{
			ContentLength: aws.Int64(512),
			LastModified:  &now,
			ETag:          aws.String("def456"),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	metadata, err := s.GetMetadata(ctx, "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if metadata.Size != 512 {
		t.Errorf("expected size 512, got %d", metadata.Size)
	}
	if metadata.ContentType != "" {
		t.Errorf("expected empty ContentType, got %s", metadata.ContentType)
	}
}

func TestS3_GetMetadata_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		headObjectError: errors.New("head error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := s.GetMetadata(ctx, "key")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestS3_GetMetadata_LowercasesCustomKeys covers #245: the SDK returns user
// metadata keys in canonical header case (x-amz-meta-encryption_key_id comes
// back as Encryption_key_id), so GetMetadata lowercases them to give callers
// the names that were written.
func TestS3_GetMetadata_LowercasesCustomKeys(t *testing.T) {
	mockS3 := &mockS3Client{
		headObjectOutput: &s3.HeadObjectOutput{
			ContentLength: aws.Int64(1),
			Metadata: map[string]string{
				"Encryption_key_id":    "key-2",
				"Encryption_algorithm": "AES-256-GCM",
				"Author":               "test",
			},
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}

	metadata, err := s.GetMetadata(context.Background(), "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	want := map[string]string{
		"encryption_key_id":    "key-2",
		"encryption_algorithm": "AES-256-GCM",
		"author":               "test",
	}
	if len(metadata.Custom) != len(want) {
		t.Fatalf("expected %d custom entries, got %v", len(want), metadata.Custom)
	}
	for k, v := range want {
		if got, ok := metadata.Custom[k]; !ok || got != v {
			t.Errorf("Custom[%q] = %q (present %v), want %q", k, got, ok, v)
		}
	}
}

// TestS3_UpdateMetadata tests metadata update
func TestS3_UpdateMetadata(t *testing.T) {
	mockS3 := &mockS3Client{
		copyObjectOutput: &s3.CopyObjectOutput{},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	metadata := &common.Metadata{
		ContentType:     "text/plain",
		ContentEncoding: "none",
		Custom: map[string]string{
			"updated": "true",
		},
	}

	err := s.UpdateMetadata(ctx, "key", metadata)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestS3_UpdateMetadata_NilMetadata(t *testing.T) {
	mockS3 := &mockS3Client{
		copyObjectOutput: &s3.CopyObjectOutput{},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	err := s.UpdateMetadata(ctx, "key", nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestS3_UpdateMetadata_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		copyObjectError: errors.New("copy error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	metadata := &common.Metadata{
		ContentType: "application/xml",
	}

	err := s.UpdateMetadata(ctx, "key", metadata)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// UpdateMetadata copies the object onto itself; S3 resets the storage class
// of such a copy to STANDARD unless the request names one, so the class the
// object already has must ride along.
func TestS3_UpdateMetadata_KeepsStorageClass(t *testing.T) {
	for _, tt := range []struct {
		name  string
		class types.StorageClass
		want  types.StorageClass
	}{
		{"standard-ia", types.StorageClassStandardIa, types.StorageClassStandardIa},
		{"onezone-ia", types.StorageClassOnezoneIa, types.StorageClassOnezoneIa},
		{"glacier-ir", types.StorageClassGlacierIr, types.StorageClassGlacierIr},
		// The v2 SDK has one zero value for an absent and an empty header.
		{"unset", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mockS3 := &mockS3Client{
				headObjectOutput: &s3.HeadObjectOutput{ETag: aws.String(`"src"`), StorageClass: tt.class},
				copyObjectOutput: &s3.CopyObjectOutput{},
			}
			s := &S3{svc: mockS3, bucket: "test-bucket"}
			if err := s.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"}); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			got := mockS3.copyObjectInput.StorageClass
			if got != tt.want {
				t.Errorf("copy StorageClass = %q, want %q", got, tt.want)
			}
		})
	}
}

// A missing source object is reported before any copy is sent.
func TestS3_UpdateMetadata_HeadError(t *testing.T) {
	mockS3 := &mockS3Client{headObjectError: awsErr("NotFound")}
	s := &S3{svc: mockS3, bucket: "test-bucket"}
	if err := s.UpdateMetadata(context.Background(), "key", nil); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("err = %v, want ErrKeyNotFound", err)
	}
	if mockS3.copyObjectInput != nil {
		t.Error("copy sent for a missing object")
	}
}

// partCopyFake records the multipart self-copy UpdateMetadata sends for an
// object over the 5 GiB CopyObject limit.
// The copy names the encryption the object has: without it S3 applies the
// default of the bucket, which may be another key.
func TestS3_UpdateMetadata_KeepsEncryption(t *testing.T) {
	const key = "arn:aws:kms:us-east-1:111122223333:key/customer"
	for _, tt := range []struct {
		name      string
		alg       types.ServerSideEncryption
		key       *string
		bucketKey *bool
		wantKey   *bool
	}{
		{"none", "", nil, nil, nil},
		{"S3 key", types.ServerSideEncryptionAes256, nil, nil, nil},
		{"KMS key with bucket key", types.ServerSideEncryptionAwsKms, aws.String(key), aws.Bool(true), aws.Bool(true)},
		// Said in the request, or the default of the bucket applies.
		{"KMS key without bucket key", types.ServerSideEncryptionAwsKms, aws.String(key), nil, aws.Bool(false)},
		{"two layers", types.ServerSideEncryptionAwsKmsDsse, aws.String(key), nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mock := &mockS3Client{
				headObjectOutput: &s3.HeadObjectOutput{ETag: aws.String(`"src"`), ServerSideEncryption: tt.alg, SSEKMSKeyId: tt.key, BucketKeyEnabled: tt.bucketKey},
				copyObjectOutput: &s3.CopyObjectOutput{},
			}
			s := &S3{svc: mock, bucket: "test-bucket"}
			if err := s.UpdateMetadata(context.Background(), "key", nil); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			in := mock.copyObjectInput
			if in == nil {
				t.Fatal("the object was not copied")
			}
			if in.ServerSideEncryption != tt.alg || aws.ToString(in.SSEKMSKeyId) != aws.ToString(tt.key) {
				t.Errorf("encryption = %q with key %q, want %q with %q", in.ServerSideEncryption, aws.ToString(in.SSEKMSKeyId), tt.alg, aws.ToString(tt.key))
			}
			got := in.BucketKeyEnabled
			if (got == nil) != (tt.wantKey == nil) || aws.ToBool(got) != aws.ToBool(tt.wantKey) {
				t.Errorf("BucketKeyEnabled = %v, want %v", got, tt.wantKey)
			}
		})
	}
}

// Encryption that the copy cannot repeat refuses the update, and nothing is
// written.
func TestS3_UpdateMetadata_UnknownEncryptionCopiesNothing(t *testing.T) {
	for name, head := range map[string]*s3.HeadObjectOutput{
		"customer key":     {SSECustomerAlgorithm: aws.String("AES256")},
		"KMS without key":  {ServerSideEncryption: types.ServerSideEncryptionAwsKms},
		"DSSE without key": {ServerSideEncryption: types.ServerSideEncryptionAwsKmsDsse},
		"other algorithm":  {ServerSideEncryption: "aws:other"},
	} {
		t.Run(name, func(t *testing.T) {
			head.ETag = aws.String(`"src"`)
			mock := &mockS3Client{headObjectOutput: head, copyObjectOutput: &s3.CopyObjectOutput{}}
			s := &S3{svc: mock, bucket: "test-bucket"}
			if err := s.UpdateMetadata(context.Background(), "key", nil); !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if mock.copyObjectInput != nil {
				t.Error("copy sent for an object whose encryption it cannot keep")
			}
		})
	}
}

type partCopyFake struct {
	*mockS3Client
	create   *s3.CreateMultipartUploadInput
	parts    []*s3.UploadPartCopyInput
	complete *s3.CompleteMultipartUploadInput
	aborts   []*s3.AbortMultipartUploadInput
	failAt   int   // 1-based part copy that fails with partErr; zero means none
	partErr  error // error of the failing part copy
}

func (f *partCopyFake) CreateMultipartUpload(_ context.Context, in *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	f.create = in
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String("up-1")}, nil
}

func (f *partCopyFake) UploadPartCopy(_ context.Context, in *s3.UploadPartCopyInput, _ ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error) {
	f.parts = append(f.parts, in)
	if len(f.parts) == f.failAt {
		return nil, f.partErr
	}
	return &s3.UploadPartCopyOutput{CopyPartResult: &types.CopyPartResult{ETag: aws.String("p")}}, nil
}

func (f *partCopyFake) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	f.complete = in
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (f *partCopyFake) AbortMultipartUpload(_ context.Context, in *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	f.aborts = append(f.aborts, in)
	return &s3.AbortMultipartUploadOutput{}, nil
}

func newPartCopyFake(size int64) *partCopyFake {
	return &partCopyFake{mockS3Client: &mockS3Client{
		headObjectOutput: &s3.HeadObjectOutput{
			ContentLength: aws.Int64(size),
			StorageClass:  types.StorageClassGlacierIr,
			ETag:          aws.String(`"src"`),
		},
		copyObjectOutput: &s3.CopyObjectOutput{},
	}}
}

// CopyObject refuses sources over 5 GiB, so UpdateMetadata copies a larger
// object onto itself with UploadPartCopy, keeping class and new metadata.
func TestS3_UpdateMetadata_OverCopyLimitUsesPartCopy(t *testing.T) {
	size := maxCopyObjectSize + 1
	fake := newPartCopyFake(size)
	s := &S3{svc: fake, bucket: "test-bucket"}
	md := &common.Metadata{ContentType: "text/plain", ContentEncoding: "gzip", Custom: map[string]string{"a": "b"}}
	if err := s.UpdateMetadata(context.Background(), "key", md); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	if fake.copyObjectInput != nil {
		t.Fatal("CopyObject was sent for an object over 5 GiB")
	}
	c := fake.create
	if c == nil {
		t.Fatal("no multipart upload was created")
	}
	if c.StorageClass != types.StorageClassGlacierIr {
		t.Errorf("StorageClass = %q, want GLACIER_IR", c.StorageClass)
	}
	if aws.ToString(c.ContentType) != "text/plain" || aws.ToString(c.ContentEncoding) != "gzip" || c.Metadata["a"] != "b" {
		t.Errorf("metadata not carried: type %q encoding %q custom %v", aws.ToString(c.ContentType), aws.ToString(c.ContentEncoding), c.Metadata)
	}
	partSize, err := autoPartSize(size, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := int((size + partSize - 1) / partSize)
	if len(fake.parts) != want {
		t.Fatalf("part copies = %d, want %d", len(fake.parts), want)
	}
	if got := aws.ToString(fake.parts[0].CopySourceRange); got != fmt.Sprintf("bytes=0-%d", partSize-1) {
		t.Errorf("first range = %q", got)
	}
	last := fake.parts[len(fake.parts)-1]
	if got, wantRange := aws.ToString(last.CopySourceRange), fmt.Sprintf("bytes=%d-%d", int64(want-1)*partSize, size-1); got != wantRange {
		t.Errorf("last range = %q, want %q", got, wantRange)
	}
	for _, p := range fake.parts {
		if aws.ToString(p.CopySource) != "test-bucket/key" || aws.ToString(p.CopySourceIfMatch) != `"src"` || aws.ToString(p.UploadId) != "up-1" {
			t.Fatalf("part %d: source %q if-match %q upload %q", aws.ToInt32(p.PartNumber), aws.ToString(p.CopySource), aws.ToString(p.CopySourceIfMatch), aws.ToString(p.UploadId))
		}
	}
	if fake.complete == nil || len(fake.complete.MultipartUpload.Parts) != want {
		t.Fatalf("complete = %+v, want %d parts", fake.complete, want)
	}
	if len(fake.aborts) != 0 {
		t.Errorf("aborts = %d after a successful copy", len(fake.aborts))
	}
}

// An object of exactly 5 GiB still takes the single CopyObject.
func TestS3_UpdateMetadata_AtCopyLimitUsesCopyObject(t *testing.T) {
	fake := newPartCopyFake(maxCopyObjectSize)
	s := &S3{svc: fake, bucket: "test-bucket"}
	if err := s.UpdateMetadata(context.Background(), "key", nil); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	if fake.copyObjectInput == nil || fake.create != nil {
		t.Fatalf("CopyObject sent %v, multipart created %v", fake.copyObjectInput != nil, fake.create != nil)
	}
}

// A failed part copy aborts the upload and returns the part error.
func TestS3_UpdateMetadata_PartCopyFailureAborts(t *testing.T) {
	boom := errors.New("part copy failed")
	fake := newPartCopyFake(maxCopyObjectSize + 1)
	fake.failAt, fake.partErr = 2, boom
	s := &S3{svc: fake, bucket: "test-bucket"}
	err := s.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the part copy error", err)
	}
	if len(fake.parts) != 2 {
		t.Errorf("part copies = %d, want the copy to stop at the failure", len(fake.parts))
	}
	if fake.complete != nil {
		t.Error("the upload was completed after a part failure")
	}
	if len(fake.aborts) != 1 || aws.ToString(fake.aborts[0].UploadId) != "up-1" || aws.ToString(fake.aborts[0].Key) != "key" {
		t.Fatalf("aborts = %+v, want one abort of up-1", fake.aborts)
	}
}

// TestS3_DeleteWithContext tests context-aware Delete
func TestS3_DeleteWithContext(t *testing.T) {
	mockS3 := &mockS3Client{
		deleteObjectOutput: &s3.DeleteObjectOutput{},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	err := s.DeleteWithContext(ctx, "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestS3_DeleteWithContext_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		deleteObjectError: errors.New("delete error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	err := s.DeleteWithContext(ctx, "key")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestS3_Exists tests object existence check
func TestS3_Exists(t *testing.T) {
	mockS3 := &mockS3Client{
		headObjectOutput: &s3.HeadObjectOutput{
			ContentLength: aws.Int64(100),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	exists, err := s.Exists(ctx, "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !exists {
		t.Fatal("expected object to exist")
	}
}

func TestS3_Exists_NotFound(t *testing.T) {
	mockS3 := &mockS3Client{
		headObjectError: awsErr("NotFound"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	exists, err := s.Exists(ctx, "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if exists {
		t.Fatal("expected object to not exist")
	}
}

func TestS3_Exists_OtherError(t *testing.T) {
	mockS3 := &mockS3Client{
		headObjectError: errors.New("access denied"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := s.Exists(ctx, "key")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestS3_ListWithContext tests context-aware list
func TestS3_ListWithContext(t *testing.T) {
	mockS3 := &mockS3Client{
		listObjectsV2Output: &s3.ListObjectsV2Output{
			Contents: []types.Object{
				{Key: aws.String("file1.txt")},
				{Key: aws.String("file2.txt")},
			},
			IsTruncated: aws.Bool(false),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	keys, err := s.ListWithContext(ctx, "")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(keys))
	}
}

func TestS3_ListWithContext_WithPagination(t *testing.T) {
	mockS3 := &mockS3Client{
		listObjectsV2Outputs: []*s3.ListObjectsV2Output{
			{
				Contents: []types.Object{
					{Key: aws.String("file1.txt")},
				},
				IsTruncated:           aws.Bool(true),
				NextContinuationToken: aws.String("token1"),
			},
			{
				Contents: []types.Object{
					{Key: aws.String("file2.txt")},
				},
				IsTruncated: aws.Bool(false),
			},
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	keys, err := s.ListWithContext(ctx, "prefix/")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(keys))
	}
}

func TestS3_ListWithContext_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		listObjectsV2Error: errors.New("list error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := s.ListWithContext(ctx, "")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestS3_ListWithOptions tests paginated list with options
func TestS3_ListWithOptions(t *testing.T) {
	now := time.Now()
	mockS3 := &mockS3Client{
		listObjectsV2Output: &s3.ListObjectsV2Output{
			Contents: []types.Object{
				{
					Key:          aws.String("file1.txt"),
					Size:         aws.Int64(100),
					ETag:         aws.String("etag1"),
					LastModified: &now,
				},
				{
					Key:          aws.String("file2.txt"),
					Size:         aws.Int64(200),
					ETag:         aws.String("etag2"),
					LastModified: &now,
				},
			},
			CommonPrefixes: []types.CommonPrefix{
				{Prefix: aws.String("dir/")},
			},
			IsTruncated:           aws.Bool(true),
			NextContinuationToken: aws.String("next-token"),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	opts := &common.ListOptions{
		Prefix:       "test/",
		Delimiter:    "/",
		MaxResults:   10,
		ContinueFrom: "start",
	}

	result, err := s.ListWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(result.Objects) != 2 {
		t.Fatalf("expected 2 objects, got %d", len(result.Objects))
	}
	if len(result.CommonPrefixes) != 1 {
		t.Fatalf("expected 1 common prefix, got %d", len(result.CommonPrefixes))
	}
	if !result.Truncated {
		t.Fatal("expected truncated to be true")
	}
	if result.NextToken != "next-token" {
		t.Fatalf("expected next-token, got %s", result.NextToken)
	}
}

func TestS3_ListWithOptions_NilOptions(t *testing.T) {
	mockS3 := &mockS3Client{
		listObjectsV2Output: &s3.ListObjectsV2Output{
			Contents:    []types.Object{},
			IsTruncated: aws.Bool(false),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	result, err := s.ListWithOptions(ctx, nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if result == nil {
		t.Fatal("expected result, got nil")
	}
}

func TestS3_ListWithOptions_NilKey(t *testing.T) {
	mockS3 := &mockS3Client{
		listObjectsV2Output: &s3.ListObjectsV2Output{
			Contents: []types.Object{
				{Key: nil}, // Nil key should be skipped
				{Key: aws.String("valid.txt")},
			},
			IsTruncated: aws.Bool(false),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	result, err := s.ListWithOptions(ctx, &common.ListOptions{})
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(result.Objects) != 1 {
		t.Fatalf("expected 1 object (nil key skipped), got %d", len(result.Objects))
	}
}

func TestS3_ListWithOptions_NilLastModified(t *testing.T) {
	mockS3 := &mockS3Client{
		listObjectsV2Output: &s3.ListObjectsV2Output{
			Contents: []types.Object{
				{
					Key:          aws.String("file.txt"),
					Size:         aws.Int64(100),
					LastModified: nil, // Should default to time.Now()
				},
			},
			IsTruncated: aws.Bool(false),
		},
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	result, err := s.ListWithOptions(ctx, &common.ListOptions{})
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(result.Objects) != 1 {
		t.Fatalf("expected 1 object, got %d", len(result.Objects))
	}
	if result.Objects[0].Metadata.LastModified.IsZero() {
		t.Fatal("expected LastModified to be set")
	}
}

func TestS3_ListWithOptions_Error(t *testing.T) {
	mockS3 := &mockS3Client{
		listObjectsV2Error: errors.New("list error"),
	}

	s := &S3{svc: mockS3, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := s.ListWithOptions(ctx, &common.ListOptions{})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}
