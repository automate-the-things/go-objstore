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
	etag        *string // ETag HeadObject reports
	completeErr error   // error of CompleteMultipartUpload
	creates     int
	complete    *s3.CompleteMultipartUploadInput
	aborted     []string // upload IDs aborted
}

func (f *selfCopyFake) HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(maxCopyObjectSize + 1), ETag: f.etag}, nil
}

func (f *selfCopyFake) CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	f.creates++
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
			if err := f.update(); !errors.Is(err, refused) {
				t.Errorf("err = %v, want %v", err, refused)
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
	err := st.copyMultipart(context.Background(), in, MaxObjectSize+1, aws.String(`"read"`))
	if !errors.Is(err, ErrObjectTooLarge) || !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("err = %v, want ErrObjectTooLarge", err)
	}
	if f.creates != 0 || f.complete != nil || len(f.aborted) != 0 {
		t.Errorf("creates = %d, completed = %v, aborted = %v, want no upload", f.creates, f.complete != nil, f.aborted)
	}
}
