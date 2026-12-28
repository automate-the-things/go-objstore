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

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// headCountFake counts the HEAD requests, the first request of every metadata
// update, and answers them with an error. Any other request panics.
type headCountFake struct {
	s3API
	heads int
}

func (f *headCountFake) HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	f.heads++
	return nil, awsErr("AccessDenied")
}

// Both ways to update metadata refuse a reserved key before any request.
func TestS3_UpdateMetadata_ReservedKey(t *testing.T) {
	const key = common.MultipartPrefix + "upload/part"
	for name, update := range map[string]func(*S3) error{
		"update": func(st *S3) error {
			return st.UpdateMetadata(context.Background(), key, &common.Metadata{})
		},
		"merge": func(st *S3) error {
			return st.mergeMetadata(context.Background(), key, func(stored *common.Metadata) *common.Metadata { return stored })
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := &headCountFake{}
			var invalid *common.ValidationError
			if err := update(&S3{svc: f, bucket: "test-bucket"}); !errors.As(err, &invalid) {
				t.Errorf("err = %v, want a ValidationError", err)
			}
			if f.heads != 0 {
				t.Errorf("HEAD requests = %d, want none", f.heads)
			}
		})
	}
}
