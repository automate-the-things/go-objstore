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
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// sdkClient returns the S3 client of the SDK for srv. Only the address, the
// path style, the region and the credentials differ from its defaults.
func sdkClient(t testing.TB, srv *httptest.Server) *s3.Client {
	t.Helper()
	cfg, err := config.LoadDefaultConfig(t.Context(),
		config.WithSharedConfigFiles(nil),
		config.WithSharedCredentialsFiles(nil),
		config.WithRegion(testRegion),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(aliceKey, testSecret, "")),
		config.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("LoadDefaultConfig: %v", err)
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(srv.URL)
		o.UsePathStyle = true
	})
}

func TestSDKClient_PutGet(t *testing.T) {
	const body = "the body of the object"
	for _, tc := range []struct {
		name    string
		start   func(http.Handler) *httptest.Server
		payload string // what the client states as the digest of its put
	}{
		{"http", httptest.NewServer, putDigest(body)},
		{"tls", httptest.NewTLSServer, putStreaming},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachManager(t, func(t *testing.T, m common.BucketManager) {
				openBucket(t, m)
				h := newServer(t, m, func(c *Config) { c.MaxUploadSize = 1 << 10 }).handler
				payload := make(chan string, 1)
				srv := tc.start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPut {
						payload <- r.Header.Get("X-Amz-Content-Sha256")
					}
					h.ServeHTTP(w, r)
				}))
				defer srv.Close()
				client := sdkClient(t, srv)

				bucket, key := aws.String("bucket"), aws.String("dir/a b+c&d.txt")
				stored, err := client.PutObject(t.Context(), &s3.PutObjectInput{
					Bucket: bucket, Key: key, Body: strings.NewReader(body),
					ContentType: aws.String("text/plain"), Metadata: map[string]string{"color": "blue"},
				})
				if err != nil {
					t.Fatalf("PutObject: %v", err)
				}
				if got := <-payload; got != tc.payload {
					t.Errorf("the client stated the payload %q, want %q", got, tc.payload)
				}
				if aws.ToString(stored.ChecksumCRC32) == "" {
					t.Error("the put did not answer the checksum the client sends by default")
				}

				got, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: bucket, Key: key})
				if err != nil {
					t.Fatalf("GetObject: %v", err)
				}
				defer func() { _ = got.Body.Close() }()
				data, err := io.ReadAll(got.Body)
				if err != nil || string(data) != body {
					t.Errorf("body = %q, %v", data, err)
				}
				if etag := aws.ToString(got.ETag); etag == "" || etag != aws.ToString(stored.ETag) {
					t.Errorf("get answers ETag %q, put %q", etag, aws.ToString(stored.ETag))
				}
				if aws.ToString(got.ContentType) != "text/plain" || got.ContentEncoding != nil ||
					!maps.Equal(got.Metadata, map[string]string{"color": "blue"}) {
					t.Errorf("type %q, encoding %q, metadata %v", aws.ToString(got.ContentType),
						aws.ToString(got.ContentEncoding), got.Metadata)
				}
			})
		})
	}
}

func TestSDKClient_DeleteObjects(t *testing.T) {
	for name, start := range map[string]func(http.Handler) *httptest.Server{
		"http": httptest.NewServer, "tls": httptest.NewTLSServer,
	} {
		t.Run(name, func(t *testing.T) {
			eachManager(t, func(t *testing.T, m common.BucketManager) {
				store := openBucket(t, m)
				put(t, store, "dir/a b+c&d<e>.txt", "x", nil)
				put(t, store, "keep", "x", nil)
				srv := start(newServer(t, m, nil).handler)
				defer srv.Close()

				got, err := sdkClient(t, srv).DeleteObjects(t.Context(), &s3.DeleteObjectsInput{
					Bucket: aws.String("bucket"),
					Delete: &types.Delete{Objects: []types.ObjectIdentifier{
						{Key: aws.String("dir/a b+c&d<e>.txt")},
						{Key: aws.String("missing")},
						{Key: aws.String("keep"), VersionId: aws.String("7")},
					}},
				})
				if err != nil {
					t.Fatalf("DeleteObjects: %v", err)
				}
				if len(got.Deleted) != 2 || aws.ToString(got.Deleted[0].Key) != "dir/a b+c&d<e>.txt" ||
					aws.ToString(got.Deleted[1].Key) != "missing" {
					t.Errorf("deleted = %+v", got.Deleted)
				}
				if len(got.Errors) != 1 || aws.ToString(got.Errors[0].Key) != "keep" ||
					aws.ToString(got.Errors[0].VersionId) != "7" || aws.ToString(got.Errors[0].Code) != "NotImplemented" {
					t.Errorf("errors = %+v", got.Errors)
				}
				if keys := bucketKeys(t, store); keys != "keep" {
					t.Errorf("the bucket holds %q", keys)
				}
			})
		})
	}
}

func TestSDKClient_BucketLocation(t *testing.T) {
	for region, want := range map[string]string{testRegion: testRegion, "us-east-1": ""} {
		t.Run(region, func(t *testing.T) {
			eachManager(t, func(t *testing.T, m common.BucketManager) {
				openBucket(t, m)
				srv := newServer(t, m, func(c *Config) { c.Region = region })
				got, err := sdkClient(t, srv.Server).GetBucketLocation(t.Context(),
					&s3.GetBucketLocationInput{Bucket: aws.String("bucket")},
					func(o *s3.Options) { o.Region = region })
				if err != nil {
					t.Fatalf("GetBucketLocation: %v", err)
				}
				if string(got.LocationConstraint) != want {
					t.Errorf("location = %q, want %q", got.LocationConstraint, want)
				}
			})
		})
	}
}
