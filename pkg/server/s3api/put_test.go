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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	signer "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server"
)

const (
	putLimit    = 64
	putUnsigned = "UNSIGNED-PAYLOAD"
)

// putServer serves m with a size limit of putLimit, as if behind TLS, so that
// it takes unsigned payloads too.
func putServer(t testing.TB, m common.BucketManager) *testServer {
	t.Helper()
	return newServer(t, m, func(c *Config) {
		c.MaxUploadSize = putLimit
		c.TLSTerminated = true
	})
}

func putDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// putDirect hands the handler a put whose body need not have the stated
// length. payload is the value of x-amz-content-sha256.
func (s *testServer) putDirect(ctx context.Context, t testing.TB, path, payload string, body io.Reader, length int64,
	header ...string,
) response {
	t.Helper()
	r := httptest.NewRequestWithContext(ctx, http.MethodPut, path, body)
	r.ContentLength = length
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	r.Header.Set("X-Amz-Content-Sha256", payload)
	err := signer.NewSigner(func(o *signer.SignerOptions) { o.DisableURIPathEscaping = true }).SignHTTP(
		t.Context(), aws.Credentials{AccessKeyID: aliceKey, SecretAccessKey: testSecret}, r, payload, "s3",
		testRegion, time.Now())
	if err != nil {
		t.Fatalf("SignHTTP: %v", err)
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	return response{status: w.Code, header: w.Header(), body: w.Body.String()}
}

// putWantObject checks that a get returns the object with this content.
func (s *testServer) putWantObject(t testing.TB, path, body string) response {
	t.Helper()
	got := s.do(t, http.MethodGet, path, "")
	got.wantStatus(t, http.StatusOK)
	if got.body != body {
		t.Fatalf("GET %s = %q, want %q", path, got.body, body)
	}
	return got
}

func TestPut(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		openBucket(t, m)
		srv := putServer(t, m)
		const path = "/bucket/dir/a%20b"
		for _, body := range []string{"first", "", strings.Repeat("x", putLimit)} {
			got := srv.do(t, "PUT", path, body, "Content-Type", "text/plain", "X-Amz-Storage-Class", "STANDARD")
			got.wantStatus(t, 200)
			stored := srv.putWantObject(t, path, body)
			etag := got.header.Get("ETag")
			if etag != stored.header.Get("ETag") || strings.Count(etag, `"`) != 2 || len(etag) < 3 {
				t.Errorf("put answers ETag %q, get %q", etag, stored.header.Get("ETag"))
			}
			if got.body != "" || stored.header.Get("Content-Type") != "text/plain" {
				t.Errorf("answer %q, stored type %q", got.body, stored.header.Get("Content-Type"))
			}
		}

		srv.do(t, "PUT", "/bucket/big", strings.Repeat("x", putLimit+1)).wantError(t, 400, "EntityTooLarge")
		srv.putDirect(t.Context(), t, "/bucket/big", putUnsigned, strings.NewReader("abcd"), 3).
			wantError(t, 400, "EntityTooLarge")
		srv.putDirect(t.Context(), t, "/bucket/big", putDigest("abc"), strings.NewReader("abc"), -1).
			wantError(t, 411, "MissingContentLength")
		srv.putDirect(t.Context(), t, "/bucket/big", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", strings.NewReader("abc"), 3).
			wantError(t, 411, "MissingContentLength")
		srv.do(t, "GET", "/bucket/big", "").wantError(t, 404, "NoSuchKey")

		srv.do(t, "PUT", "/no-bucket/key", "x").wantError(t, 404, "NoSuchBucket")
		srv.do(t, "PUT", "/bucket/a//b", "x").wantError(t, 400, "InvalidArgument")
	})
}

func TestPutIfNoneMatchIsRefused(t *testing.T) {
	m := memoryManager(t)
	openBucket(t, m)
	srv := putServer(t, m)
	for _, header := range [][2]string{
		{"If-None-Match", "*"}, {"If-None-Match", `"tag"`}, {"If-None-Match", ""},
		{"If-Match", `"tag"`}, {"If-Modified-Since", "x"}, {"If-Unmodified-Since", "x"}, {"If-Range", "x"},
		{"Content-Range", "bytes 0-0/9"}, {"Cache-Control", "no-store"}, {"Content-Disposition", "inline"},
		{"Content-Language", "en"}, {"Expires", "0"},
		{"x-amz-copy-source", "/bucket/other"},
		{"x-amz-server-side-encryption", "AES256"}, {"x-amz-server-side-encryption-customer-key", "k"},
		{"x-amz-acl", "private"}, {"x-amz-grant-read", "id=1"}, {"x-amz-tagging", "a=b"},
		{"x-amz-object-lock-mode", "GOVERNANCE"}, {"x-amz-object-lock-legal-hold", "ON"},
		{"x-amz-storage-class", "GLACIER"}, {"x-amz-website-redirect-location", "/x"},
		{"x-amz-write-offset-bytes", "3"}, {"x-amz-expected-bucket-owner", "1"}, {"x-amz-new-function", "1"},
	} {
		t.Run(header[0], func(t *testing.T) {
			srv.do(t, "PUT", "/bucket/key", "x", header[0], header[1]).wantError(t, 501, "NotImplemented")
			srv.do(t, "GET", "/bucket/key", "").wantError(t, 404, "NoSuchKey")
		})
	}
}

// putStore does with a put what the test sets.
func TestPutMetadata(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := putServer(t, m)
		srv.do(t, "PUT", "/bucket/key", "x", "Content-Type", "text/plain", "Content-Encoding", "aws-chunked, gzip",
			"x-amz-meta-Color", "blue", "x-amz-meta-two", "a", "x-amz-meta-two", "b").wantStatus(t, 200)
		md, err := store.GetMetadata(t.Context(), "key")
		if err != nil {
			t.Fatal(err)
		}
		if md.ContentType != "text/plain" || md.ContentEncoding != "gzip" ||
			!maps.Equal(md.Custom, map[string]string{"color": "blue", "two": "a,b"}) {
			t.Errorf("stored metadata = %+v", md)
		}

		for _, name := range markerFields {
			for _, spelling := range []string{name, strings.ToUpper(name)} {
				srv.do(t, "PUT", "/bucket/refused", "x", "x-amz-meta-"+spelling, "v").wantError(t, 400, "InvalidArgument")
			}
		}
		srv.do(t, "PUT", "/bucket/refused", "x", "x-amz-meta-bad", "\xff").wantError(t, 400, "InvalidArgument")
		srv.putDirect(t.Context(), t, "/bucket/refused", putDigest("x"), strings.NewReader("x"), 1,
			"x-amz-meta-long", strings.Repeat("v", server.MaxMetadataSize)).wantError(t, 400, "MetadataTooLarge")
		srv.do(t, "GET", "/bucket/refused", "").wantError(t, 404, "NoSuchKey")
	})
}

type putStore struct {
	common.Storage
	put func(body io.Reader) error
	md  common.Metadata
	err error // from GetMetadata
}

func (s *putStore) PutWithMetadata(_ context.Context, _ string, body io.Reader, _ *common.Metadata) error {
	return s.put(body)
}

func (s *putStore) GetMetadata(context.Context, string) (*common.Metadata, error) {
	md := s.md
	return &md, s.err
}

type putManager struct {
	common.BucketManager
	store common.Storage
}

func (m *putManager) Bucket(context.Context, string) (common.Storage, error) { return m.store, nil }

func putReadAll(body io.Reader) error {
	_, err := io.Copy(io.Discard, body)
	return err
}

func TestPutStores(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store *putStore
		sent  string // the digest is always that of "abc"
		code  string
		etag  string
	}{
		{"asks for the tag", &putStore{put: putReadAll, md: common.Metadata{ETag: `"t"`}}, "abc", "", `"t"`},
		{"has no tag", &putStore{put: putReadAll, err: errors.New("gone")}, "abc", "", ""},
		{"fails", &putStore{put: func(io.Reader) error { return errors.New("disk") }}, "abc", "InternalError", ""},
		{"does not read", &putStore{put: func(io.Reader) error { return nil }}, "abc", "InternalError", ""},
		{"hides a failed body", &putStore{put: func(r io.Reader) error { _ = putReadAll(r); return nil }}, "abd",
			"XAmzContentSHA256Mismatch", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := putServer(t, &putManager{store: tc.store})
			got := srv.putDirect(t.Context(), t, "/bucket/key", putDigest("abc"), strings.NewReader(tc.sent), 3)
			if tc.code != "" {
				got.wantError(t, map[bool]int{true: 500, false: 400}[tc.code == "InternalError"], tc.code)
				return
			}
			got.wantStatus(t, 200)
			if got.header.Get("ETag") != tc.etag {
				t.Errorf("ETag = %q, want %q", got.header.Get("ETag"), tc.etag)
			}
		})
	}
}
