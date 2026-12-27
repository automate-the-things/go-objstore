//go:build awss3

package s3

import (
	"context"
	"errors"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// selfCopyFake serves an object one byte over the CopyObject limit and records
// the multipart self-copy UpdateMetadata sends for it.
type selfCopyFake struct {
	s3API
	etag        *string                    // ETag HeadObject reports
	head        func(*s3.HeadObjectOutput) // changes what HeadObject reports
	completeErr error                      // error of CompleteMultipartUpload
	creates     int
	create      *s3.CreateMultipartUploadInput
	complete    *s3.CompleteMultipartUploadInput
	aborted     []string // upload IDs aborted
}

func (f *selfCopyFake) HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	out := &s3.HeadObjectOutput{ContentLength: aws.Int64(maxCopyObjectSize + 1), ETag: f.etag}
	if f.head != nil {
		f.head(out)
	}
	return out, nil
}

func (f *selfCopyFake) CreateMultipartUpload(_ context.Context, in *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	f.creates++
	f.create = in
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String("copy-1")}, nil
}

func (f *selfCopyFake) UploadPartCopy(context.Context, *s3.UploadPartCopyInput, ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error) {
	return &s3.UploadPartCopyOutput{CopyPartResult: &types.CopyPartResult{ETag: aws.String("part")}}, nil
}

func (f *selfCopyFake) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	f.complete = in
	if f.completeErr != nil {
		return nil, f.completeErr
	}
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (f *selfCopyFake) AbortMultipartUpload(_ context.Context, in *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	f.aborted = append(f.aborted, aws.ToString(in.UploadId))
	return &s3.AbortMultipartUploadOutput{}, nil
}

func (f *selfCopyFake) update() error {
	st := &S3{svc: f, bucket: "bucket-one"}
	return st.UpdateMetadata(context.Background(), "big", &common.Metadata{ContentType: "text/plain"})
}

// The completion carries the ETag that was read, so S3 refuses it when the
// object was replaced in the meantime.
func TestS3_CopyMultipart_CompleteIsConditional(t *testing.T) {
	f := &selfCopyFake{etag: aws.String(`"read"`)}
	if err := f.update(); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	if f.complete == nil {
		t.Fatal("the upload was not completed")
	}
	if got := aws.ToString(f.complete.IfMatch); got != `"read"` {
		t.Errorf("IfMatch = %q, want the ETag that was read", got)
	}
	if len(f.aborted) != 0 {
		t.Errorf("aborted = %v after a successful copy", f.aborted)
	}
}

// A refused completion aborts the upload and returns the error.
func TestS3_CopyMultipart_RefusedCompleteAborts(t *testing.T) {
	for _, code := range []string{"PreconditionFailed", "ConditionalRequestConflict"} {
		t.Run(code, func(t *testing.T) {
			refused := awsErr(code)
			f := &selfCopyFake{etag: aws.String(`"read"`), completeErr: refused}
			if err := f.update(); !errors.Is(err, refused) || !errors.Is(err, ErrObjectChanged) {
				t.Errorf("err = %v, want ErrObjectChanged and %v", err, refused)
			}
			if len(f.aborted) != 1 || f.aborted[0] != "copy-1" {
				t.Errorf("aborted = %v, want one abort of copy-1", f.aborted)
			}
		})
	}
}

// Without an ETag a write in the meantime cannot be detected, so no upload is
// started.
func TestS3_CopyMultipart_NoETagStartsNothing(t *testing.T) {
	for name, etag := range map[string]*string{"nil": nil, "empty": aws.String("")} {
		t.Run(name, func(t *testing.T) {
			f := &selfCopyFake{etag: etag}
			if err := f.update(); !errors.Is(err, errNoSourceETag) {
				t.Errorf("err = %v, want errNoSourceETag", err)
			}
			if f.creates != 0 || f.complete != nil || len(f.aborted) != 0 {
				t.Errorf("creates = %d, completed = %v, aborted = %v, want no upload", f.creates, f.complete != nil, f.aborted)
			}
		})
	}
}

// A source over the maximum is refused before an upload is created.
func TestS3_CopyMultipart_TooLargeStartsNothing(t *testing.T) {
	f := &selfCopyFake{}
	st := &S3{svc: f, bucket: "bucket-one"}
	in := &s3.CopyObjectInput{Bucket: aws.String("bucket-one"), Key: aws.String("big"), CopySource: aws.String("bucket-one/big")}
	err := st.copyMultipart(context.Background(), in, maxObjectSize+1, aws.String(`"read"`))
	if !errors.Is(err, errObjectTooLarge) || !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("err = %v, want errObjectTooLarge", err)
	}
	if f.creates != 0 || f.complete != nil || len(f.aborted) != 0 {
		t.Errorf("creates = %d, completed = %v, aborted = %v, want no upload", f.creates, f.complete != nil, f.aborted)
	}
}

// The replacement keeps the encryption of the source: without it S3 applies
// the default of the bucket, which may be another key.
func TestS3_CopyMultipart_KeepsEncryption(t *testing.T) {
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
			f := &selfCopyFake{etag: aws.String(`"read"`), head: func(h *s3.HeadObjectOutput) {
				h.ServerSideEncryption, h.SSEKMSKeyId, h.BucketKeyEnabled = tt.alg, tt.key, tt.bucketKey
			}}
			if err := f.update(); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			if f.create == nil || f.complete == nil {
				t.Fatal("the object was not copied")
			}
			if f.create.ServerSideEncryption != tt.alg {
				t.Errorf("ServerSideEncryption = %q, want %q", f.create.ServerSideEncryption, tt.alg)
			}
			if got := aws.ToString(f.create.SSEKMSKeyId); got != aws.ToString(tt.key) {
				t.Errorf("SSEKMSKeyId = %q, want %q", got, aws.ToString(tt.key))
			}
			got := f.create.BucketKeyEnabled
			if (got == nil) != (tt.wantKey == nil) || aws.ToBool(got) != aws.ToBool(tt.wantKey) {
				t.Errorf("BucketKeyEnabled = %v, want %v", got, tt.wantKey)
			}
		})
	}
}

// Encryption settings that a copy cannot carry refuse the update before
// anything is written.
func TestS3_CopyMultipart_UnknownEncryptionStartsNothing(t *testing.T) {
	for name, head := range map[string]func(*s3.HeadObjectOutput){
		"customer key":     func(h *s3.HeadObjectOutput) { h.SSECustomerAlgorithm = aws.String("AES256") },
		"KMS without key":  func(h *s3.HeadObjectOutput) { h.ServerSideEncryption = types.ServerSideEncryptionAwsKms },
		"DSSE without key": func(h *s3.HeadObjectOutput) { h.ServerSideEncryption = types.ServerSideEncryptionAwsKmsDsse },
		"other algorithm":  func(h *s3.HeadObjectOutput) { h.ServerSideEncryption = "aws:other" },
	} {
		t.Run(name, func(t *testing.T) {
			f := &selfCopyFake{etag: aws.String(`"read"`), head: head}
			if err := f.update(); !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if f.creates != 0 || f.complete != nil {
				t.Errorf("creates = %d, completed = %v, want no upload", f.creates, f.complete != nil)
			}
		})
	}
}

// racedFake changes the object while its parts are copied.
type racedFake struct {
	*taggedFake
	race func(*taggedFake) // runs with the first part copy
}

func (f *racedFake) UploadPartCopy(ctx context.Context, in *s3.UploadPartCopyInput, opts ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error) {
	if len(f.parts) == 0 {
		f.race(f.taggedFake)
	}
	return f.taggedFake.UploadPartCopy(ctx, in, opts...)
}

func (f *racedFake) update() error {
	st := &S3{svc: f, bucket: "test-bucket"}
	return st.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
}

// A change of tags, annotations or encryption does not change the ETag, so they
// are read again before the completion, and a change aborts the upload.
func TestS3_CopyMultipart_ChangedMeanwhile(t *testing.T) {
	denied := awsErr("AccessDenied")
	tag := func(k, v string) types.Tag { return types.Tag{Key: aws.String(k), Value: aws.String(v)} }
	for _, tt := range []struct {
		name string
		race func(*taggedFake)
		want error
	}{
		{"tag value", func(f *taggedFake) { f.tags = []types.Tag{tag("a", "2"), tag("b", "1")} }, ErrObjectChanged},
		{"tag added", func(f *taggedFake) { f.tags = append(f.tags, tag("c", "1")) }, ErrObjectChanged},
		{"tags removed", func(f *taggedFake) { f.tags = nil }, ErrObjectChanged},
		{"annotation added", func(f *taggedFake) {
			f.annotations = []*s3.ListObjectAnnotationsOutput{{}, {Annotations: make([]types.AnnotationEntry, 1)}}
		}, ErrObjectChanged},
		{"encryption changed", func(f *taggedFake) {
			f.headObjectOutput.ServerSideEncryption = types.ServerSideEncryptionAwsKms
			f.headObjectOutput.SSEKMSKeyId = aws.String("key-2")
		}, ErrObjectChanged},
		{"tags not readable", func(f *taggedFake) { f.tagErr = denied }, denied},
		{"annotations not readable", func(f *taggedFake) { f.annotationErr = denied }, denied},
		{"tags in another order", func(f *taggedFake) { f.tags = []types.Tag{tag("b", "1"), tag("a", "1")} }, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &racedFake{taggedFake: newTaggedFake(), race: tt.race}
			f.tags = []types.Tag{tag("a", "1"), tag("b", "1")}
			err := f.update()
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if tt.want == nil {
				if f.complete == nil || len(f.aborts) != 0 {
					t.Errorf("completed = %v, aborts = %d, want a completed copy", f.complete != nil, len(f.aborts))
				}
				return
			}
			if f.complete != nil {
				t.Error("the upload was completed")
			}
			if len(f.aborts) != 1 || aws.ToString(f.aborts[0].UploadId) != "up-1" {
				t.Errorf("aborts = %+v, want one abort of up-1", f.aborts)
			}
		})
	}
}
