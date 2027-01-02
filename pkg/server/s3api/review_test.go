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

// Package s3api serves the S3 REST API, path-style, over any
// common.BucketManager. Every request is signed with Signature Version 4;
// there is no anonymous access.
package s3api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server"
)

// heldBody says when its first byte is read, and ends when it is released.
type heldBody struct {
	reading, release chan struct{}
	sent             bool
}

func (b *heldBody) Read(p []byte) (int, error) {
	if b.sent {
		return 0, io.EOF
	}
	b.sent = true
	close(b.reading)
	<-b.release
	return copy(p, "x"), nil
}

// A delete of a bucket waits for the put that is still reading its body, and
// then finds the object.
func TestDeleteBucketWaitsForPut(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := putServer(t, m)
		body := &heldBody{reading: make(chan struct{}), release: make(chan struct{})}
		stored, deleted := make(chan response, 1), make(chan response, 1)
		go func() { stored <- srv.putDirect(t.Context(), t, "/bucket/key", putUnsigned, body, 1) }()
		<-body.reading

		// A delete that is given up leaves the bucket usable.
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		r := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/bucket", nil)
		if got := srv.direct(t, r, putDigest("")); got.status < 400 {
			t.Errorf("DELETE during a put = %d", got.status)
		}

		go func() { deleted <- srv.do(t, "DELETE", "/bucket", "") }()
		select {
		case got := <-deleted:
			t.Errorf("DELETE = %d before the put was done", got.status)
			deleted <- got
		case <-time.After(50 * time.Millisecond):
		}
		srv.do(t, "HEAD", "/bucket", "").wantStatus(t, 200) // others go on
		close(body.release)
		(<-stored).wantStatus(t, 200)
		(<-deleted).wantError(t, 409, "BucketNotEmpty")
		if keys := bucketKeys(t, store); keys != "key" {
			t.Errorf("the bucket holds %q", keys)
		}
	})
}

// changingStore replaces its object after each of the first reads of the
// metadata.
type changingStore struct {
	common.Storage
	changes int32
	version atomic.Int32
}

func (s *changingStore) GetMetadata(context.Context, string) (*common.Metadata, error) {
	n := s.version.Load()
	if n < s.changes {
		s.version.Add(1)
	}
	return &common.Metadata{ETag: fmt.Sprintf("tag-%02d", n), Size: 7, Custom: map[string]string{"v": fmt.Sprintf("%02d", n)}}, nil
}

func (s *changingStore) GetWithContext(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(fmt.Sprintf("body-%02d", s.version.Load()))), nil
}

func TestGetSendsOneVersion(t *testing.T) {
	for _, rng := range []string{"", "bytes=5-6"} {
		store := &changingStore{changes: 3}
		srv := newServer(t, &storeManager{store: store}, nil)
		var header []string
		want, status := "body-03", 200
		if rng != "" {
			header, want, status = []string{"Range", rng}, "03", 206
		}
		got := srv.do(t, "GET", "/bucket/key", "", header...)
		got.wantStatus(t, status)
		if got.body != want || got.header.Get("ETag") != `"tag-03"` || got.header.Get("X-Amz-Meta-V") != "03" {
			t.Errorf("range %q: body %q with headers %v", rng, got.body, got.header)
		}
	}
	srv := newServer(t, &storeManager{store: &changingStore{changes: 1000}}, nil)
	srv.do(t, "GET", "/bucket/key", "").wantError(t, 503, "ServiceUnavailable")

	// Without a tag nothing tells the versions apart.
	srv = newServer(t, &fakeManager{store: &fakeStore{body: "abc", md: common.Metadata{Size: 3}}}, nil)
	srv.do(t, "GET", "/bucket/key", "").wantError(t, 501, "NotImplemented")
}

func TestExpectedBucketOwnerIsRefused(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		if err := m.CreateBucket(t.Context(), "empty"); err != nil {
			t.Fatal(err)
		}
		put(t, store, "key", "x", nil)
		for _, value := range []string{"someone", ""} {
			for _, call := range [][3]string{
				{"DELETE", "/bucket/key"}, {"DELETE", "/empty"}, {"PUT", "/new-bucket"}, {"PUT", "/bucket/key"},
				{"GET", "/bucket/key"}, {"GET", "/bucket"}, {"POST", "/bucket?delete", deleteXML("key")},
			} {
				srv.do(t, call[0], call[1], call[2], "x-amz-expected-bucket-owner", value).
					wantError(t, 501, "NotImplemented")
			}
		}
		if keys := bucketKeys(t, store); keys != "key" {
			t.Errorf("the bucket holds %q", keys)
		}
		if got := bucketNames(t, srv.do(t, "GET", "/", "")); got != "bucket empty" {
			t.Errorf("buckets = %q", got)
		}
	})
}

// A backslash separates segments on Windows, so a key with one could name
// another object than the one that was authorized.
func TestBackslashKeyIsRefused(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		put(t, store, "dir/key", "x", nil)
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			srv.do(t, method, "/bucket/dir%5Ckey", "").wantError(t, 400, "InvalidArgument")
		}
		srv.do(t, "POST", "/bucket/dir%5Ckey?uploads", "").wantError(t, 400, "InvalidArgument")
		if got := srv.deleteAll(t, deleteXML(`dir\key`)); got != `dir\key=InvalidArgument` {
			t.Errorf("DeleteObjects = %q", got)
		}
		if keys := bucketKeys(t, store); keys != "dir/key" {
			t.Errorf("the bucket holds %q", keys)
		}
	})
	for key, want := range map[string]bool{
		"a/b": false, "a.b/c d": false, "a./b": true, "a/b.": true, "a/b ": true, "a/b:stream": true,
	} {
		if got := hasWindowsAlias(key); got != want {
			t.Errorf("hasWindowsAlias(%q) = %t", key, got)
		}
	}
}

// The handler reads the query as the signature covers it.
func TestQueryIsReadAsSigned(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		put(t, store, "a+b", "x", nil)
		put(t, store, "a b", "x", nil)
		for prefix, want := range map[string]string{"a+": "a+b", "a%2B": "a+b", "a%20": "a b"} {
			// The signer turns a plus sign into a space, so the sent form is set after it.
			signed := strings.ReplaceAll(prefix, "+", "%2B")
			r, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/bucket?list-type=2&prefix="+signed, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			sign(t, r, aliceKey, testSecret, "")
			r.URL.RawQuery = "list-type=2&prefix=" + prefix
			resp, err := srv.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			got := listPage(t, response{status: resp.StatusCode, header: resp.Header, body: string(body), err: err})
			if len(got.Contents) != 1 || got.Contents[0].Key != want {
				t.Errorf("prefix %s lists %+v, want %q", prefix, got.Contents, want)
			}
		}
		for _, uri := range []string{
			"/bucket?prefix=b&prefix=a", "/bucket?prefix=a&prefix=a", "/bucket?list-type=2&list-type=2",
			"/bucket/key?uploadId=2&uploadId=1",
		} {
			srv.do(t, "GET", uri, "").wantError(t, 400, "InvalidArgument")
		}
	})
}

func TestDeleteObjectsReadsWholeDocument(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		put(t, store, "a", "x", nil)
		put(t, store, "b", "x", nil)
		for _, tail := range []string{
			deleteXML("b"), "text", "<cut", "</Delete>", "<!DOCTYPE x>", "&amp;", `<?xml version="1.0"?>`,
		} {
			srv.do(t, "POST", "/bucket?delete", deleteXML("a")+tail).wantError(t, 400, "MalformedXML")
		}
		srv.do(t, "POST", "/bucket?delete", "text"+deleteXML("a")).wantError(t, 400, "MalformedXML")
		if keys := bucketKeys(t, store); keys != "a b" {
			t.Errorf("the bucket holds %q", keys)
		}
		doc := "\ufeff" + `<?xml version="1.0"?>` + "\n<!-- c -->" + deleteXML("a") + "\r\n\t <!-- c --><?pi x?>"
		if got := srv.deleteAll(t, doc); got != "a" {
			t.Errorf("DeleteObjects = %q", got)
		}
	})
}

func TestCreateBucketVerifiesChecksum(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		srv := newServer(t, m, func(c *Config) { c.TLSTerminated = true })
		const crc = "x-amz-checksum-crc32"
		cfg := locationXML(testRegion)
		srv.do(t, "PUT", "/bucket", cfg, crc, "AAAAAA==").wantError(t, 400, "BadDigest")
		srv.do(t, "PUT", "/bucket", cfg, crc, "x").wantError(t, 400, "InvalidRequest")
		srv.do(t, "PUT", "/bucket", "", crc, "AAAAAQ==").wantError(t, 400, "BadDigest")
		srv.do(t, "PUT", "/bucket", cfg, "x-amz-checksum-sha512", "x").wantError(t, 501, "NotImplemented")
		srv.do(t, "PUT", "/bucket", cfg, "x-amz-sdk-checksum-algorithm", "CRC32").wantError(t, 400, "InvalidRequest")
		srv.putChunked(t, "/bucket", cfg, crc, "AAAAAA==").wantError(t, 400, "BadDigest")
		if got := bucketNames(t, srv.do(t, "GET", "/", "")); got != "" {
			t.Errorf("buckets = %q", got)
		}
		srv.do(t, "PUT", "/bucket", "", crc, "AAAAAA==").wantStatus(t, 200)
	})
}

func TestMinimumConfigTakesUploads(t *testing.T) {
	m := memoryManager(t)
	openBucket(t, m)
	srv := newServer(t, m, nil)
	srv.do(t, "PUT", "/bucket/key", "body").wantStatus(t, 200)
	srv.putWantObject(t, "/bucket/key", "body")
	if srv.handler.maxUpload != server.MaxUploadSize {
		t.Errorf("the largest upload is %d", srv.handler.maxUpload)
	}
	cfg := Config{Keys: newKeys(t), Authorizer: adapters.NewNoOpAuthorizer(), Region: testRegion, MaxUploadSize: -1,
		Buckets: func(context.Context, *adapters.Principal) (common.BucketManager, error) { return m, nil }}
	if _, err := NewHandler(cfg); !errors.Is(err, ErrInvalidMaxUploadSize) {
		t.Errorf("NewHandler = %v, want ErrInvalidMaxUploadSize", err)
	}
}

// The owner in a listing is that of the bucket, whoever asks.
func TestOwnerIsSharedByPrincipals(t *testing.T) {
	m := memoryManager(t)
	put(t, openBucket(t, m), "key", "x", nil)
	tenant := func(context.Context, *adapters.Principal) (Owner, error) { return Owner{"tenant-7", "Seven"}, nil }
	for name, tc := range map[string]struct {
		owner func(context.Context, *adapters.Principal) (Owner, error)
		want  string
	}{
		"default": {nil, "<Owner><ID>objstore</ID><DisplayName>objstore</DisplayName></Owner>"},
		"stated":  {tenant, "<Owner><ID>tenant-7</ID><DisplayName>Seven</DisplayName></Owner>"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newServer(t, m, func(c *Config) { c.Owner = tc.owner })
			for _, id := range []string{aliceKey, bobKey} {
				for _, uri := range []string{"/", "/bucket", "/bucket?list-type=2&fetch-owner=true"} {
					got := srv.doAs(t, id, "GET", uri, "")
					got.wantStatus(t, 200)
					if !strings.Contains(got.body, tc.want) {
						t.Errorf("%s of %s = %s", uri, id, got.body)
					}
				}
			}
		})
	}
	srv := newServer(t, m, func(c *Config) {
		c.Owner = func(context.Context, *adapters.Principal) (Owner, error) { return Owner{}, errors.New("lookup") }
	})
	for _, uri := range []string{"/", "/bucket"} {
		srv.do(t, "GET", uri, "").wantError(t, 500, "InternalError")
	}
}
