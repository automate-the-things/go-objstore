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
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// openBucket creates a bucket and returns its store.
func openBucket(t testing.TB, m common.BucketManager) common.Storage {
	t.Helper()
	if err := m.CreateBucket(t.Context(), "bucket"); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	store, err := m.Bucket(t.Context(), "bucket")
	if err != nil {
		t.Fatalf("Bucket: %v", err)
	}
	return store
}

func signedRequest(t testing.TB, srv *testServer, path string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	sign(t, r, aliceKey, testSecret, "")
	return r
}

func put(t testing.TB, store common.Storage, key, body string, md *common.Metadata) {
	t.Helper()
	if err := store.PutWithMetadata(t.Context(), key, strings.NewReader(body), md); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
}

func TestGetHeadDelete(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		put(t, store, "dir/a b+c.txt", "hello world", &common.Metadata{
			ContentType: "text/plain", ContentEncoding: "br", Custom: map[string]string{"color": "blue"},
		})
		md, err := store.GetMetadata(t.Context(), "dir/a b+c.txt")
		if err != nil {
			t.Fatal(err)
		}
		const path = "/bucket/dir/a%20b%2Bc.txt"
		for _, method := range []string{"GET", "HEAD"} {
			got := srv.do(t, method, path, "")
			got.wantStatus(t, 200)
			want := map[string]string{
				"Content-Type": "text/plain", "Content-Encoding": "br", "X-Amz-Meta-Color": "blue",
				"Content-Length": "11", "Accept-Ranges": "bytes",
				"Etag": `"` + strings.Trim(md.ETag, `"`) + `"`,
			}
			for name, value := range want {
				if got.header.Get(name) != value {
					t.Errorf("%s: %s = %q, want %q", method, name, got.header.Get(name), value)
				}
			}
			if got.header.Get("Last-Modified") == "" {
				t.Errorf("%s: no Last-Modified", method)
			}
			body := "hello world"
			if method == "HEAD" {
				body = ""
			}
			if got.body != body || got.err != nil {
				t.Errorf("%s: body = %q, %v", method, got.body, got.err)
			}
		}

		put(t, store, "empty", "", nil)
		empty := srv.do(t, "GET", "/bucket/empty", "")
		empty.wantStatus(t, 200)
		if empty.length != 0 || empty.header.Get("Content-Type") != defaultContentType {
			t.Errorf("empty object: length %d, type %q", empty.length, empty.header.Get("Content-Type"))
		}

		srv.do(t, "GET", "/bucket/missing", "").wantError(t, 404, "NoSuchKey")
		srv.do(t, "HEAD", "/bucket/missing", "").wantStatus(t, 404)
		srv.do(t, "GET", "/no-bucket/key", "").wantError(t, 404, "NoSuchBucket")
		srv.do(t, "DELETE", "/no-bucket/key", "").wantError(t, 404, "NoSuchBucket")
		for _, key := range []string{"a//b", "a/../b", "/a", "a.metadata.json"} {
			srv.do(t, "GET", "/bucket/"+key, "").wantError(t, 400, "InvalidArgument")
			srv.do(t, "DELETE", "/bucket/"+key, "").wantError(t, 400, "InvalidArgument")
		}

		srv.do(t, "DELETE", path, "", "If-Match", `"other"`).wantError(t, 501, "NotImplemented")
		srv.do(t, "GET", path, "").wantStatus(t, 200)
		srv.do(t, "DELETE", path, "").wantStatus(t, 204)
		srv.do(t, "GET", path, "").wantError(t, 404, "NoSuchKey")
		srv.do(t, "DELETE", path, "").wantStatus(t, 204)
	})
}

func TestKeyHasOneSpelling(t *testing.T) {
	t.Run("refused before the store", func(t *testing.T) {
		managers := 0
		srv := newServer(t, nil, func(c *Config) {
			c.Buckets = func(context.Context, *adapters.Principal) (common.BucketManager, error) {
				managers++
				return nil, errors.New("not reached")
			}
		})
		for _, key := range []string{
			"/", "/a", "//a", "a//b", "a/", "a//", ".", "./", "./a", "a/.", "a/./", "a/./b",
			"..", "../", "../a", "a/..", "a/../", "a/../b", "a/b/../../c",
		} {
			for _, method := range []string{"GET", "HEAD", "PUT", "DELETE", "POST", "PATCH"} {
				got := srv.do(t, method, "/bucket/"+key, "")
				if method == "HEAD" {
					got.wantStatus(t, 400)
					continue
				}
				if !strings.Contains(got.body, "<Code>InvalidArgument</Code>") || got.status != 400 {
					t.Errorf("%s %q = %d %s", method, key, got.status, got.body)
				}
			}
		}
		if managers != 0 {
			t.Errorf("asked for a manager %d times", managers)
		}
	})

	// Dots inside a name are part of it.
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		openBucket(t, m)
		srv := putServer(t, m)
		for _, key := range []string{"a.b", "a..b", ".a/b.", "..a/b..", "x/...", "x/.../y"} {
			if key == "x/.../y" {
				// local stores a key as a file, which cannot hold another one.
				srv.do(t, "DELETE", "/bucket/x/...", "").wantStatus(t, 204)
			}
			srv.do(t, "PUT", "/bucket/"+key, key).wantStatus(t, 200)
			srv.putWantObject(t, "/bucket/"+key, key)
			srv.do(t, "HEAD", "/bucket/"+key, "").wantStatus(t, 200)
		}
	})
}

// local keeps "a/" and "a" in one file, so a call on the first would reach an
// object the authorizer was not asked about.
func TestKeyWithTrailingSlashIsRefused(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := multipartServer(t, m)
		put(t, store, "a", "kept", nil)
		upload := srv.createUpload(t, "/bucket/a")
		part := srv.uploadPart(t, upload, 1, "changed")
		id := strings.TrimPrefix(upload, "/bucket/a")

		for _, call := range [][3]string{
			{"GET", ""}, {"HEAD", ""}, {"PUT", "", "changed"}, {"DELETE", ""}, {"GET", id},
			{"POST", "?uploads"}, {"PUT", id + "&partNumber=1", "changed"},
			{"POST", id, completeXML(part)}, {"DELETE", id},
		} {
			got := srv.do(t, call[0], "/bucket/a/"+call[1], call[2])
			if got.status != 400 || call[0] != "HEAD" && !strings.Contains(got.body, "<Code>InvalidArgument</Code>") {
				t.Errorf("%s %q = %d %s", call[0], call[1], got.status, got.body)
			}
		}

		if got := srv.deleteAll(t, deleteXML("a/")); got != "a/=InvalidArgument" {
			t.Errorf("delete of several keys = %q", got)
		}

		if got := srv.do(t, "GET", "/bucket/a", ""); got.body != "kept" {
			t.Errorf("the object is now %d %q", got.status, got.body)
		}
		if got := bucketKeys(t, store); got != "a" {
			t.Errorf("the bucket holds %q", got)
		}
		if got := srv.uploads(t, ""); got != "a" {
			t.Errorf("uploads = %q", got)
		}
	})
}

// denyResource refuses every call on one resource.
type denyResource struct {
	adapters.Authorizer
	resource string
}

func (a denyResource) Authorize(ctx context.Context, p *adapters.Principal, action, resource string) error {
	if resource == a.resource {
		return adapters.ErrInsufficientPermissions
	}
	return a.Authorizer.Authorize(ctx, p, action, resource)
}

// deleteXML returns the document that deletes keys.
func deleteXML(keys ...string) string {
	var b strings.Builder
	b.WriteString(`<Delete xmlns="` + s3Namespace + `">`)
	for _, key := range keys {
		b.WriteString("<Object><Key>" + key + "</Key></Object>")
	}
	return b.String() + "</Delete>"
}

// deleteAll sends a delete of several keys and returns the deleted ones, and
// the others with the code of their error.
func (s *testServer) deleteAll(t testing.TB, body string, header ...string) string {
	t.Helper()
	resp := s.do(t, "POST", "/bucket?delete", body, header...)
	resp.wantStatus(t, 200)
	var got deleteBody
	if err := xml.Unmarshal([]byte(resp.body), &got); err != nil {
		t.Fatalf("answer %q: %v", resp.body, err)
	}
	var out []string
	for _, d := range got.Deleted {
		out = append(out, d.Key)
	}
	for _, e := range got.Errors {
		if e.VersionID != nil {
			e.Key += "@" + *e.VersionID
		}
		if e.Message == "" {
			t.Errorf("the error of %q has no message", e.Key)
		}
		out = append(out, e.Key+"="+e.Code)
	}
	return strings.Join(out, " ")
}

func TestDeleteObjects(t *testing.T) {
	const uri = "/bucket?delete"
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		audit := &recordingAudit{}
		srv := newServer(t, m, func(c *Config) {
			c.Audit = audit
			c.TLSTerminated = true
			c.Authorizer = denyResource{adapters.NewNoOpAuthorizer(), "bucket/denied"}
		})
		fill := func(keys ...string) {
			t.Helper()
			for _, key := range keys {
				put(t, store, key, "x", nil)
			}
		}
		check := func(got, want, left string) {
			t.Helper()
			if got != want {
				t.Errorf("answer = %q, want %q", got, want)
			}
			if keys := bucketKeys(t, store); keys != left {
				t.Errorf("the bucket holds %q, want %q", keys, left)
			}
		}

		fill("a", "b", "dir/c&d", "keep")
		check(srv.deleteAll(t, deleteXML("a", "missing", "dir/c&amp;d", "a")), "a missing dir/c&d a", "b keep")

		fill("a", "denied")
		audit.lines = nil
		doc := strings.Replace(deleteXML("a", "x//y", "denied", "keep", "b"), "<Key>keep</Key>",
			"<Key>keep</Key><VersionId>7</VersionId>", 1)
		check(srv.deleteAll(t, doc), "a b x//y=InvalidArgument denied=AccessDenied keep@7=NotImplemented", "denied keep")
		const from = " 127.0.0.1  "
		want := "OBJECT_DELETED alice-id alice bucket/a" + from + "0 SUCCESS false\n" +
			"OBJECT_DELETED alice-id alice bucket/x//y" + from + "0 FAILURE true\n" +
			`AUTH "alice-id" "alice"` + from + "authorization denied: " + adapters.ErrInsufficientPermissions.Error() + "\n" +
			"OBJECT_DELETED alice-id alice bucket/keep" + from + "0 FAILURE true\n" +
			"OBJECT_DELETED alice-id alice bucket/b" + from + "0 SUCCESS false"
		if got := strings.Join(audit.lines, "\n"); got != want {
			t.Errorf("audited\n%s, want\n%s", got, want)
		}

		// A condition is refused, and an empty version ID is one too.
		for _, field := range []string{"<ETag>x</ETag>", "<Size>1</Size>", "<VersionId></VersionId>"} {
			got := srv.deleteAll(t, strings.Replace(deleteXML("keep"), "</Key>", "</Key>"+field, 1))
			if key, code, _ := strings.Cut(got, "="); strings.TrimSuffix(key, "@") != "keep" || code != "NotImplemented" {
				t.Errorf("%s: answer = %q", field, got)
			}
		}

		fill("a")
		quiet := strings.Replace(deleteXML("a", "x//y"), "</Delete>", "<Quiet>true</Quiet></Delete>", 1)
		check(srv.deleteAll(t, quiet), "x//y=InvalidArgument", "denied keep")

		most := make([]string, maxDeleteKeys)
		for i := range most {
			most[i] = "k"
		}
		if got := srv.deleteAll(t, deleteXML(most...)); strings.Count(got, "k") != maxDeleteKeys {
			t.Errorf("%d keys: answer = %.100q", maxDeleteKeys, got)
		}
		padded := deleteXML("missing")
		padded += strings.Repeat(" ", maxDeleteBody-len(padded))
		check(srv.deleteAll(t, padded), "missing", "denied keep")

		one := deleteXML("keep")
		for name, body := range map[string]string{
			"too many keys":  deleteXML(append(most, "keep")...),
			"too long":       padded + " ",
			"empty":          "",
			"cut off":        strings.TrimSuffix(one, "</Delete>"),
			"other document": strings.ReplaceAll(one, "Delete", "Remove"),
			"no keys":        deleteXML(),
			"no key":         "<Delete><Object><VersionId>1</VersionId></Object></Delete>",
			"bad quiet":      strings.Replace(one, "</Delete>", "<Quiet>x</Quiet></Delete>", 1),
		} {
			t.Run(name, func(t *testing.T) {
				srv.do(t, "POST", uri, body).wantError(t, 400, "MalformedXML")
			})
		}
		srv.do(t, "POST", uri, strings.Replace(one, "</Delete>", "<New/></Delete>", 1)).wantError(t, 501, "NotImplemented")
		for _, name := range []string{"If-Match", "x-amz-mfa", "x-amz-bypass-governance-retention"} {
			srv.do(t, "POST", uri, one, name, "x").wantError(t, 501, "NotImplemented")
		}
		srv.do(t, "POST", "/no-bucket?delete", one).wantError(t, 404, "NoSuchBucket")

		// The body must be verified before anything is deleted.
		send := func(payload, body string, length int64, header ...string) response {
			t.Helper()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, uri, strings.NewReader(body))
			r.ContentLength = length
			return srv.direct(t, r, payload, header...)
		}
		const crc = "x-amz-checksum-crc32"
		size := int64(len(one))
		send(putDigest(one), one, -1).wantError(t, 411, "MissingContentLength")
		send(putDigest("other"), one, size).wantError(t, 400, "XAmzContentSHA256Mismatch")
		send(putUnsigned, one, size).wantError(t, 400, "InvalidRequest")
		send(putUnsigned, one, size, crc, "AAAAAA==").wantError(t, 400, "BadDigest")
		check("", "", "denied keep")
		sum := binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE([]byte(one)))
		send(putUnsigned, one, size, crc, base64.StdEncoding.EncodeToString(sum)).wantStatus(t, 200)
		check("", "", "denied")
	})
}

// A failure of the store is an entry of the answer, without its cause.
func TestDeleteObjectsStoreFails(t *testing.T) {
	store := &fakeStore{err: errors.New("disk on fire")}
	srv := newServer(t, &fakeManager{store: store}, nil)
	got := srv.do(t, "POST", "/bucket?delete", deleteXML("a", "b"))
	got.wantStatus(t, 200)
	if strings.Count(got.body, "<Code>InternalError</Code>") != 2 || strings.Contains(got.body, "fire") {
		t.Errorf("answer = %s", got.body)
	}
	store.err = fmt.Errorf("store: %w", common.ErrBucketNotFound)
	srv.do(t, "POST", "/bucket?delete", deleteXML("a", "b")).wantError(t, 404, "NoSuchBucket")
}

func bucketKeys(t testing.TB, store common.Storage) string {
	t.Helper()
	keys, err := store.ListWithContext(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(keys, " ")
}

func TestRange(t *testing.T) {
	const content = "0123456789"
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		put(t, store, "key", content, nil)
		put(t, store, "empty", "", nil)
		for _, tc := range []struct {
			value, body, contentRange string
		}{
			{"bytes=0-3", "0123", "bytes 0-3/10"},
			{"bytes=4-4", "4", "bytes 4-4/10"},
			{"bytes=7-", "789", "bytes 7-9/10"},
			{"bytes=7-99", "789", "bytes 7-9/10"},
			{"bytes=7-99999999999999999999", "789", "bytes 7-9/10"},
			{"bytes=0-", content, "bytes 0-9/10"},
			{"bytes=-3", "789", "bytes 7-9/10"},
			{"bytes=-99", content, "bytes 0-9/10"},

			// Ignored: the whole object is the answer.
			{"bytes=3-1", content, ""},
			{"bytes=0-1,3-4", content, ""},
			{"bytes=+1-2", content, ""},
			{"bytes=-", content, ""},
			{"bytes=1", content, ""},
			{"bytes", content, ""},
			{"items=0-1", content, ""},
		} {
			status := 200
			if tc.contentRange != "" {
				status = 206
			}
			got := srv.do(t, "GET", "/bucket/key", "", "Range", tc.value)
			if got.status != status || got.body != tc.body || got.header.Get("Content-Range") != tc.contentRange ||
				got.length != int64(len(tc.body)) {
				t.Errorf("%s: %d %q, Content-Range %q, length %d", tc.value, got.status, got.body,
					got.header.Get("Content-Range"), got.length)
			}
			head := srv.do(t, "HEAD", "/bucket/key", "", "Range", tc.value)
			if head.status != status || head.length != int64(len(tc.body)) ||
				head.header.Get("Content-Range") != tc.contentRange {
				t.Errorf("HEAD %s: %d, length %d", tc.value, head.status, head.length)
			}
		}

		for _, value := range []string{"bytes=10-", "bytes=10-12", "bytes=-0", "bytes=99999999999999999999-"} {
			got := srv.do(t, "GET", "/bucket/key", "", "Range", value)
			got.wantError(t, 416, "InvalidRange")
			if cr := got.header.Get("Content-Range"); cr != "bytes */10" {
				t.Errorf("%s: Content-Range = %q", value, cr)
			}
		}
		srv.do(t, "GET", "/bucket/empty", "", "Range", "bytes=0-").wantError(t, 416, "InvalidRange")
		srv.do(t, "GET", "/bucket/empty", "", "Range", "bytes=-1").wantError(t, 416, "InvalidRange")

		etag := srv.do(t, "HEAD", "/bucket/key", "").header.Get("ETag")
		for cond, status := range map[string]int{etag: 206, `"other"`: 200, "Thu, 01 Jan 2099 00:00:00 GMT": 200} {
			srv.do(t, "GET", "/bucket/key", "", "Range", "bytes=0-1", "If-Range", cond).wantStatus(t, status)
		}
	})
}

func TestConditionalGet(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		put(t, store, "key", "content", nil)
		etag := srv.do(t, "HEAD", "/bucket/key", "").header.Get("ETag")
		bare := strings.Trim(etag, `"`)
		for _, tc := range []struct {
			name, value string
			status      int
		}{
			{"If-Match", etag, 200},
			{"If-Match", bare, 200},
			{"If-Match", "*", 200},
			{"If-Match", `"other", ` + etag, 200},
			{"If-Match", `"other"`, 412},
			{"If-Match", "W/" + etag, 412},
			{"If-None-Match", etag, 304},
			{"If-None-Match", bare, 304},
			{"If-None-Match", "W/" + etag, 304},
			{"If-None-Match", "*", 304},
			{"If-None-Match", `"other"`, 200},
		} {
			for _, method := range []string{"GET", "HEAD"} {
				got := srv.do(t, method, "/bucket/key", "", tc.name, tc.value)
				if got.status != tc.status {
					t.Errorf("%s %s: %s = %d, want %d", method, tc.name, tc.value, got.status, tc.status)
				}
				if tc.status == 304 && (got.header.Get("ETag") != etag || got.body != "") {
					t.Errorf("%s: 304 with ETag %q and body %q", method, got.header.Get("ETag"), got.body)
				}
			}
		}
		srv.do(t, "GET", "/bucket/key", "", "If-Match", `"other"`).wantError(t, 412, "PreconditionFailed")
		srv.do(t, "GET", "/bucket/key", "", "If-Match", etag, "If-None-Match", etag).wantStatus(t, 304)
		srv.do(t, "GET", "/bucket/missing", "", "If-None-Match", "*").wantError(t, 404, "NoSuchKey")
	})
}

// fakeManager hands out one store for every bucket.
type fakeManager struct {
	common.BucketManager
	store *fakeStore
}

func (m *fakeManager) Bucket(context.Context, string) (common.Storage, error) { return m.store, nil }

// fakeStore holds one object with the metadata a test gives it.
type fakeStore struct {
	common.Storage
	md      common.Metadata
	body    string
	readErr error // returned after body
	err     error // returned by delete
}

func (s *fakeStore) GetMetadata(context.Context, string) (*common.Metadata, error) {
	md := s.md
	return &md, nil
}

func (s *fakeStore) GetWithContext(context.Context, string) (io.ReadCloser, error) {
	r := io.Reader(strings.NewReader(s.body))
	if s.readErr != nil {
		r = io.MultiReader(r, failingReader{s.readErr})
	}
	return io.NopCloser(r), nil
}

func (s *fakeStore) DeleteWithContext(context.Context, string) error { return s.err }

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestEncryptedObject(t *testing.T) {
	for _, marker := range append([]string{"Encryption_key_id"}, markerFields...) {
		t.Run(marker, func(t *testing.T) {
			store := &fakeStore{body: "plaintext", md: common.Metadata{
				Size: 1234, ETag: "tag", Custom: map[string]string{marker: "hidden-value", "color": "blue"},
			}}
			srv := newServer(t, &fakeManager{store: store}, nil)
			for _, method := range []string{"GET", "HEAD"} {
				got := srv.do(t, method, "/bucket/key", "")
				got.wantStatus(t, 200)
				if got.header.Get("Content-Length") != "" || got.header.Get("Accept-Ranges") != "" {
					t.Errorf("%s: headers %v state a length or offer ranges", method, got.header)
				}
				if got.header.Get("X-Amz-Meta-Color") != "blue" {
					t.Errorf("%s: other metadata is missing: %v", method, got.header)
				}
				for name, values := range got.header {
					if strings.Contains(strings.Join(values, ""), "hidden-value") {
						t.Errorf("%s: %s carries the marker", method, name)
					}
				}
				if method == "GET" && (got.body != "plaintext" || got.err != nil) {
					t.Errorf("body = %q, %v", got.body, got.err)
				}
			}
			for _, value := range []string{"bytes=0-3", "bytes=5000-", "bytes=-3", "bytes=-0"} {
				got := srv.do(t, "GET", "/bucket/key", "", "Range", value)
				got.wantError(t, 501, "NotImplemented")
				if cr := got.header.Get("Content-Range"); cr != "" {
					t.Errorf("%s: Content-Range = %q", value, cr)
				}
			}
		})
	}
}

// A body that ends early must not look complete to the client.
func TestBrokenBody(t *testing.T) {
	encrypted := map[string]string{"encryption_key_id": "k"}
	for _, tc := range []struct {
		name  string
		store *fakeStore
	}{
		{"short", &fakeStore{body: "abc", md: common.Metadata{Size: 10, ETag: "tag"}}},
		{"error", &fakeStore{body: "abc", readErr: errors.New("disk"), md: common.Metadata{Size: 10, ETag: "tag"}}},
		{"error without a length", &fakeStore{body: "abc", readErr: errors.New("tag"),
			md: common.Metadata{Size: 10, ETag: "tag", Custom: encrypted}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(t, &fakeManager{store: tc.store}, nil)
			r := signedRequest(t, srv, "/bucket/key")
			resp, err := srv.Client().Do(r)
			if err != nil {
				return // broken off before the headers were sent
			}
			defer func() { _ = resp.Body.Close() }()
			if data, err := io.ReadAll(resp.Body); err == nil {
				t.Errorf("got %d with a complete body %q", resp.StatusCode, data)
			}
		})
	}

	store := &fakeStore{body: "abc", md: common.Metadata{Size: 10, ETag: "tag"}, err: errors.New("disk detail")}
	srv := newServer(t, &fakeManager{store: store}, nil)
	srv.do(t, "GET", "/bucket/key", "", "Range", "bytes=5-6").wantError(t, 500, "InternalError")
	srv.do(t, "DELETE", "/bucket/key", "").wantError(t, 500, "InternalError")
}

// An entity tag is quoted once, whatever the store returns.
func TestETagIsQuotedOnce(t *testing.T) {
	for stored, want := range map[string]string{`tag`: `"tag"`, `"tag"`: `"tag"`, `W/"tag"`: `"tag"`, ``: ``} {
		srv := newServer(t, &fakeManager{store: &fakeStore{md: common.Metadata{ETag: stored}}}, nil)
		if got := srv.do(t, "HEAD", "/bucket/key", "").header.Get("ETag"); got != want {
			t.Errorf("ETag of %q = %q, want %q", stored, got, want)
		}
	}
}
