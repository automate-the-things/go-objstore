//go:build awss3

package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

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
	abortErr    error                      // error of AbortMultipartUpload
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
	if f.abortErr != nil {
		return nil, f.abortErr
	}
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
	err := st.copyMultipart(context.Background(), in,
		&s3.HeadObjectOutput{ContentLength: aws.Int64(maxObjectSize + 1), ETag: aws.String(`"read"`)})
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
		// The first answer stays as the client got it.
		head := *f.headObjectOutput
		f.headObjectOutput = &head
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
		// None of these changes the ETag.
		{"storage class", func(f *taggedFake) { f.headObjectOutput.StorageClass = types.StorageClassStandardIa }, ErrObjectChanged},
		{"user metadata", func(f *taggedFake) { f.headObjectOutput.Metadata = map[string]string{"owner": "other"} }, ErrObjectChanged},
		{"content type", func(f *taggedFake) { f.headObjectOutput.ContentType = aws.String("text/html") }, ErrObjectChanged},
		{"content encoding", func(f *taggedFake) { f.headObjectOutput.ContentEncoding = aws.String("gzip") }, ErrObjectChanged},
		{"cache control", func(f *taggedFake) { f.headObjectOutput.CacheControl = aws.String("no-cache") }, ErrObjectChanged},
		{"content disposition", func(f *taggedFake) { f.headObjectOutput.ContentDisposition = aws.String("inline") }, ErrObjectChanged},
		{"content language", func(f *taggedFake) { f.headObjectOutput.ContentLanguage = aws.String("de") }, ErrObjectChanged},
		{"expires", func(f *taggedFake) { f.headObjectOutput.Expires = aws.Time(time.Unix(2, 0)) }, ErrObjectChanged},
		{"expires, no date", func(f *taggedFake) { f.headObjectOutput.ExpiresString = aws.String("0") }, ErrObjectChanged},
		{"website redirect", func(f *taggedFake) { f.headObjectOutput.WebsiteRedirectLocation = aws.String("/other") }, ErrObjectChanged},
		{"event hold", func(f *taggedFake) { f.headObjectOutput.ObjectLockEventHold = types.ObjectLockEventHoldOn }, ErrObjectChanged},
		{"version", func(f *taggedFake) { f.headObjectOutput.VersionId = aws.String("v2") }, ErrObjectChanged},
		{"written again", func(f *taggedFake) { f.headObjectOutput.LastModified = aws.Time(time.Unix(2, 0)) }, ErrObjectChanged},
		{"legal hold", func(f *taggedFake) { f.headObjectOutput.ObjectLockLegalHoldStatus = types.ObjectLockLegalHoldStatusOn }, ErrObjectChanged},
		{"retention", func(f *taggedFake) {
			f.headObjectOutput.ObjectLockMode = types.ObjectLockModeCompliance
			f.headObjectOutput.ObjectLockRetainUntilDate = aws.Time(time.Now().Add(time.Hour))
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

// copyServer is an endpoint that holds one object over 5 GiB. tagging and
// annotations answer the two subresource queries.
type copyServer struct {
	*httptest.Server
	mu        sync.Mutex
	creates   int
	completes int
}

func newCopyServer(t *testing.T, tagging, annotations http.HandlerFunc) *copyServer {
	t.Helper()
	c := &copyServer{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodHead:
			w.Header().Set("ETag", `"read"`)
			w.Header().Set("Content-Length", strconv.FormatInt(maxCopyObjectSize+1, 10))
		case r.Method == http.MethodGet && q.Has("acl"):
			_, _ = io.WriteString(w, `<AccessControlPolicy><Owner><ID>o</ID></Owner><AccessControlList><Grant>`+
				`<Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="CanonicalUser"><ID>o</ID></Grantee>`+
				`<Permission>FULL_CONTROL</Permission></Grant></AccessControlList></AccessControlPolicy>`)
		case r.Method == http.MethodGet && q.Has("tagging"):
			tagging(w, r)
		case r.Method == http.MethodGet:
			annotations(w, r)
		case r.Method == http.MethodPost && q.Has("uploads"):
			c.creates++
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>copy-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Has("partNumber"):
			_, _ = io.WriteString(w, `<CopyPartResult><ETag>"part"</ETag></CopyPartResult>`)
		case r.Method == http.MethodPost && q.Has("uploadId"):
			c.completes++
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"whole"</ETag></CompleteMultipartUploadResult>`)
		default:
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	t.Cleanup(c.Close)
	return c
}

// An endpoint that ignores the annotation or the tagging query answers with the
// object. That answer is not read as "no annotations" or "no tags": the update
// is refused, and the object is not read to its end.
func TestS3_CopyMultipart_ObjectBytesForSubresource(t *testing.T) {
	const (
		noTags        = `<?xml version="1.0"?><Tagging xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><TagSet/></Tagging>`
		noAnnotations = `<?xml version="1.0"?><ListObjectAnnotationsOutput><Annotations/></ListObjectAnnotationsOutput>`
		objectSize    = 64 << 20
	)
	send := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
	}
	var sent int // bytes of the large object the client took
	large := func(start string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, start)
			chunk := bytes.Repeat([]byte(" "), 64<<10)
			for sent = 0; sent < objectSize; sent += len(chunk) {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}
	}
	for _, tt := range []struct {
		name                 string
		tagging, annotations http.HandlerFunc
		ok                   bool
	}{
		{"both known", send(noTags), send(noAnnotations), true},
		{"annotations: text", send(noTags), send("the bytes of the object"), false},
		{"annotations: text before XML", send(noTags), send("object " + noAnnotations), false},
		{"annotations: other XML", send(noTags), send("<html><body/></html>"), false},
		{"annotations: nothing", send(noTags), send(""), false},
		{"annotations: large object", send(noTags), large("<ListObjectAnnotationsOutput>"), false},
		{"annotations: error document", send(noTags), send("<ListObjectAnnotationsError><Code>InternalError</Code></ListObjectAnnotationsError>"), false},
		{"tags: error document", send("<TaggingError><Code>InternalError</Code></TaggingError>"), send(noAnnotations), false},
		{"tags: text", send("the bytes of the object"), send(noAnnotations), false},
		{"tags: large object", large("<Tagging>"), send(noAnnotations), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sent = 0
			srv := newCopyServer(t, tt.tagging, tt.annotations)
			st := signingS3(t, &partServer{Server: srv.Server})
			err := st.UpdateMetadata(context.Background(), "big", &common.Metadata{ContentType: "text/plain"})
			srv.Close() // waits for the handlers
			if tt.ok {
				if err != nil || srv.completes != 1 {
					t.Errorf("err = %v, completes = %d, want one completed copy", err, srv.completes)
				}
				return
			}
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if srv.creates != 0 || srv.completes != 0 {
				t.Errorf("creates = %d, completes = %d, want no upload", srv.creates, srv.completes)
			}
			if sent >= objectSize {
				t.Error("the client read the whole object")
			}
		})
	}
}
