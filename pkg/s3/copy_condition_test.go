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
	"io"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// storedObject is the state of an object that a copy changes.
type storedObject struct {
	etag  string
	class types.StorageClass
	key   string // KMS key
}

// replacedFake holds one small object, which another writer replaces between
// the HEAD and the COPY of a metadata update.
type replacedFake struct {
	s3API
	object storedObject
	next   *storedObject // stored after the HEAD
	late   *storedObject // stored after the COPY has selected its source
	copies int
}

func (f *replacedFake) HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	out := &s3.HeadObjectOutput{
		ContentLength:        aws.Int64(1),
		ETag:                 aws.String(f.object.etag),
		StorageClass:         f.object.class,
		ServerSideEncryption: types.ServerSideEncryptionAwsKms,
		SSEKMSKeyId:          aws.String(f.object.key),
	}
	if f.next != nil {
		f.object = *f.next
	}
	return out, nil
}

func (f *replacedFake) CopyObject(_ context.Context, in *s3.CopyObjectInput, _ ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	f.copies++
	if m := aws.ToString(in.CopySourceIfMatch); m != "" && m != f.object.etag {
		return nil, awsErr(codePreconditionFailed)
	}
	if f.late != nil {
		f.object = *f.late
	}
	if m := aws.ToString(in.IfMatch); m != "" && m != f.object.etag {
		return nil, awsErr(codeConditionalConflict)
	}
	f.object.class, f.object.key = in.StorageClass, aws.ToString(in.SSEKMSKeyId)
	return &s3.CopyObjectOutput{}, nil
}

// A replacement that lands between the HEAD and the COPY keeps its own storage
// class and encryption, and the update reports the change.
func TestS3_UpdateMetadata_ReplacedBeforeCopy(t *testing.T) {
	first := storedObject{etag: `"one"`, class: types.StorageClassStandardIa, key: "key-one"}
	second := storedObject{etag: `"two"`, class: types.StorageClassGlacierIr, key: "key-two"}
	f := &replacedFake{object: first, next: &second}
	st := &S3{svc: f, bucket: "bucket-one"}
	err := st.UpdateMetadata(context.Background(), "small", &common.Metadata{ContentType: "text/plain"})
	if !errors.Is(err, ErrObjectChanged) {
		t.Errorf("err = %v, want ErrObjectChanged", err)
	}
	if f.object != second {
		t.Errorf("object = %+v, want the replacement %+v", f.object, second)
	}
}

// A replacement that lands after the COPY has selected its source is kept too:
// the write itself names the ETag.
func TestS3_UpdateMetadata_ReplacedDuringCopy(t *testing.T) {
	first := storedObject{etag: `"one"`, class: types.StorageClassStandardIa, key: "key-one"}
	second := storedObject{etag: `"two"`, class: types.StorageClassGlacierIr, key: "key-two"}
	f := &replacedFake{object: first, late: &second}
	st := &S3{svc: f, bucket: "bucket-one"}
	err := st.UpdateMetadata(context.Background(), "small", &common.Metadata{ContentType: "text/plain"})
	if !errors.Is(err, ErrObjectChanged) {
		t.Errorf("err = %v, want ErrObjectChanged", err)
	}
	if f.object != second {
		t.Errorf("object = %+v, want the replacement %+v", f.object, second)
	}
}

// Without an ETag a write in the meantime cannot be detected, so nothing is
// copied.
func TestS3_UpdateMetadata_NoETagCopiesNothing(t *testing.T) {
	f := &replacedFake{object: storedObject{key: "key-one"}}
	st := &S3{svc: f, bucket: "bucket-one"}
	if err := st.UpdateMetadata(context.Background(), "small", nil); !errors.Is(err, errNoSourceETag) {
		t.Errorf("err = %v, want errNoSourceETag", err)
	}
	if f.copies != 0 {
		t.Errorf("copies = %d, want none", f.copies)
	}
}

// A copy that replaces the metadata drops every header its request does not name,
// so it names the ones that common.Metadata has no field for.
func TestS3_UpdateMetadata_KeepsHeaders(t *testing.T) {
	expires := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	want := []string{"no-cache", "attachment", "de", expires.String(), "/other"}
	bothCopies(t, func(t *testing.T, f *lockedFake) {
		h := f.headObjectOutput
		h.CacheControl, h.ContentDisposition, h.ContentLanguage = &want[0], &want[1], &want[2]
		h.Expires, h.ExpiresString, h.WebsiteRedirectLocation = &expires, aws.String(expires.Format(http.TimeFormat)), &want[4]
		if err := f.update(); err != nil {
			t.Fatalf("UpdateMetadata: %v", err)
		}
		var got []string
		if c := f.copied; c != nil {
			got = []string{aws.ToString(c.CacheControl), aws.ToString(c.ContentDisposition), aws.ToString(c.ContentLanguage),
				aws.ToTime(c.Expires).String(), aws.ToString(c.WebsiteRedirectLocation)}
		} else if c := f.create; c != nil && f.complete != nil {
			got = []string{aws.ToString(c.CacheControl), aws.ToString(c.ContentDisposition), aws.ToString(c.ContentLanguage),
				aws.ToTime(c.Expires).String(), aws.ToString(c.WebsiteRedirectLocation)}
		}
		if !slices.Equal(got, want) {
			t.Errorf("headers = %q, want %q", got, want)
		}
	})
}

// The request takes Expires only as a date. Another value would be lost, so
// nothing is written.
func TestS3_UpdateMetadata_ExpiresIsNoDate(t *testing.T) {
	bothCopies(t, func(t *testing.T, f *lockedFake) {
		f.headObjectOutput.ExpiresString = aws.String("0")
		if err := f.update(); !errors.Is(err, common.ErrNotSupported) {
			t.Errorf("err = %v, want ErrNotSupported", err)
		}
		if f.copied != nil || f.create != nil {
			t.Errorf("copied = %v, created = %v, want nothing sent", f.copied != nil, f.create != nil)
		}
	})
}

// keyFactory encrypts with a key ID and leaves the bytes as they are.
type keyFactory string

func (k keyFactory) DefaultKeyID() string { return string(k) }
func (k keyFactory) Close() error         { return nil }
func (k keyFactory) GetEncrypter(id string) (common.Encrypter, error) {
	return keyEncrypter(id), nil
}

type keyEncrypter string

func (k keyEncrypter) Algorithm() string { return "test" }
func (k keyEncrypter) KeyID() string     { return string(k) }
func (k keyEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}
func (k keyEncrypter) Decrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}

// wrappedFake holds an object of the encrypted storage. next replaces the object
// right after the first HEAD. A copy fails when its source has another ETag.
type wrappedFake struct {
	*lockedFake
	next *s3.HeadObjectOutput
}

func (f *wrappedFake) HeadObject(ctx context.Context, in *s3.HeadObjectInput, opts ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	out, err := f.lockedFake.HeadObject(ctx, in, opts...)
	if f.next != nil {
		f.headObjectOutput, f.next = f.next, nil
	}
	return out, err
}

func (f *wrappedFake) CopyObject(ctx context.Context, in *s3.CopyObjectInput, opts ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	if aws.ToString(in.CopySourceIfMatch) != aws.ToString(f.headObjectOutput.ETag) {
		return nil, awsErr(codePreconditionFailed)
	}
	return f.lockedFake.CopyObject(ctx, in, opts...)
}

func (f *wrappedFake) UploadPartCopy(ctx context.Context, in *s3.UploadPartCopyInput, opts ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error) {
	if aws.ToString(in.CopySourceIfMatch) != aws.ToString(f.headObjectOutput.ETag) {
		return nil, awsErr(codePreconditionFailed)
	}
	return f.lockedFake.UploadPartCopy(ctx, in, opts...)
}

func newWrappedFake(f *lockedFake) *wrappedFake {
	f.headObjectOutput.Metadata = map[string]string{"Encryption_key_id": "key-a", "Encryption_algorithm": "test", "Owner": "alice"}
	return &wrappedFake{lockedFake: f}
}

// written returns the user metadata of the published copy, or nil without one.
func (f *wrappedFake) written() map[string]string {
	switch {
	case f.copied != nil:
		return f.copied.Metadata
	case f.complete != nil:
		return f.create.Metadata
	}
	return nil
}

// A nil update through the encrypted storage keeps the key ID that the object
// was written under, over 5 GiB too, after the default key has changed.
func TestS3_EncryptedUpdateMetadata_NilKeepsKeyID(t *testing.T) {
	bothCopies(t, func(t *testing.T, l *lockedFake) {
		f := newWrappedFake(l)
		st := common.NewEncryptedStorage(&S3{svc: f, bucket: "test-bucket"}, keyFactory("key-b"))
		if err := st.UpdateMetadata(context.Background(), "key", nil); err != nil {
			t.Fatalf("UpdateMetadata: %v", err)
		}
		want := map[string]string{"encryption_key_id": "key-a", "encryption_algorithm": "test"}
		if got := f.written(); !maps.Equal(got, want) {
			t.Errorf("user metadata = %v, want %v", got, want)
		}
	})
}

// A replacement under another key that lands between the read of the key ID and
// the update is kept: the old key ID must not be written onto its bytes.
func TestS3_EncryptedUpdateMetadata_ReplacedUnderOtherKey(t *testing.T) {
	bothCopies(t, func(t *testing.T, l *lockedFake) {
		f := newWrappedFake(l)
		next := *f.headObjectOutput
		next.ETag = aws.String(`"other"`)
		next.Metadata = map[string]string{"Encryption_key_id": "key-c", "Encryption_algorithm": "test"}
		f.next = &next
		st := common.NewEncryptedStorage(&S3{svc: f, bucket: "test-bucket"}, keyFactory("key-b"))
		err := st.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
		if !errors.Is(err, ErrObjectChanged) {
			t.Errorf("err = %v, want ErrObjectChanged", err)
		}
		if f.copied != nil || f.complete != nil {
			t.Errorf("published %v, want nothing", f.written())
		}
		if f.create != nil && len(f.aborts) != 1 {
			t.Errorf("aborts = %d, want one", len(f.aborts))
		}
	})
}
