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
	"testing"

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
	if m := aws.ToString(in.CopySourceIfMatch); m != "" && m != f.object.etag {
		return nil, awsErr(codePreconditionFailed)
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
