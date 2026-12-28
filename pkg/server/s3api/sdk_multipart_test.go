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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestSDKClient_Multipart(t *testing.T) {
	for name, start := range map[string]func(http.Handler) *httptest.Server{
		"http": httptest.NewServer, "tls": httptest.NewTLSServer,
	} {
		t.Run(name, func(t *testing.T) {
			eachManager(t, func(t *testing.T, m common.BucketManager) {
				openBucket(t, m)
				srv := start(multipartServer(t, m).handler)
				defer srv.Close()
				client := sdkClient(t, srv)
				bucket, key := aws.String("bucket"), aws.String("dir/a b+c&d.bin")

				created, err := client.CreateMultipartUpload(t.Context(), &s3.CreateMultipartUploadInput{
					Bucket: bucket, Key: key, ContentType: aws.String("text/plain"),
				})
				if err != nil {
					t.Fatalf("CreateMultipartUpload: %v", err)
				}
				bodies := []string{bigPart, strings.Repeat("q", common.MinPartSize), "tail"}
				var parts []types.CompletedPart
				for i, body := range bodies {
					number := aws.Int32(int32(i + 1)) // #nosec G115 -- a few parts
					part, err := client.UploadPart(t.Context(), &s3.UploadPartInput{
						Bucket: bucket, Key: key, UploadId: created.UploadId, PartNumber: number,
						Body: strings.NewReader(body),
					})
					if err != nil {
						t.Fatalf("UploadPart %d: %v", *number, err)
					}
					if aws.ToString(part.ChecksumCRC32) == "" {
						t.Error("the part did not answer the checksum the client sends by default")
					}
					// The upload manager of the SDK repeats the checksum too.
					parts = append(parts, types.CompletedPart{
						PartNumber: number, ETag: part.ETag, ChecksumCRC32: part.ChecksumCRC32,
					})
				}

				listed, err := client.ListMultipartUploads(t.Context(), &s3.ListMultipartUploadsInput{Bucket: bucket})
				if err != nil {
					t.Fatalf("ListMultipartUploads: %v", err)
				}
				if len(listed.Uploads) != 1 || aws.ToString(listed.Uploads[0].Key) != *key ||
					aws.ToString(listed.Uploads[0].UploadId) != *created.UploadId || listed.Uploads[0].Initiated == nil {
					t.Errorf("uploads = %+v", listed.Uploads)
				}

				done, err := client.CompleteMultipartUpload(t.Context(), &s3.CompleteMultipartUploadInput{
					Bucket: bucket, Key: key, UploadId: created.UploadId,
					MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
				})
				if err != nil {
					t.Fatalf("CompleteMultipartUpload: %v", err)
				}
				got, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: bucket, Key: key})
				if err != nil {
					t.Fatalf("GetObject: %v", err)
				}
				defer func() { _ = got.Body.Close() }()
				data, err := io.ReadAll(got.Body)
				if err != nil || string(data) != strings.Join(bodies, "") {
					t.Errorf("read %d bytes, %v; they are not those of the parts", len(data), err)
				}
				if etag := aws.ToString(got.ETag); etag == "" || etag != aws.ToString(done.ETag) {
					t.Errorf("get answers ETag %q, complete %q", etag, aws.ToString(done.ETag))
				}

				_, err = client.AbortMultipartUpload(t.Context(), &s3.AbortMultipartUploadInput{
					Bucket: bucket, Key: key, UploadId: created.UploadId,
				})
				if missing := (*types.NoSuchUpload)(nil); !errors.As(err, &missing) {
					t.Errorf("abort of a completed upload = %v, want NoSuchUpload", err)
				}
			})
		})
	}
}
