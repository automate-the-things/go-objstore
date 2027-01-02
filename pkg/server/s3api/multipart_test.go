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
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server"
)

// bigPart is the smallest part that another one may follow.
var bigPart = strings.Repeat("p", common.MinPartSize)

// multipartServer serves m with room for one part of the minimum size, as if
// behind TLS.
func multipartServer(t testing.TB, m common.BucketManager) *testServer {
	t.Helper()
	return newServer(t, m, func(c *Config) {
		c.MaxUploadSize = common.MinPartSize
		c.TLSTerminated = true
	})
}

// createUpload begins an upload and returns the address of its calls.
func (s *testServer) createUpload(t testing.TB, path string, header ...string) string {
	t.Helper()
	got := s.do(t, "POST", path+"?uploads", "", header...)
	got.wantStatus(t, 200)
	var body createUploadBody
	if err := xml.Unmarshal([]byte(got.body), &body); err != nil {
		t.Fatalf("body %q: %v", got.body, err)
	}
	if want, _ := url.PathUnescape(path); body.UploadID == "" || "/"+body.Bucket+"/"+body.Key != want {
		t.Fatalf("CreateMultipartUpload = %+v", body)
	}
	return path + "?uploadId=" + url.QueryEscape(body.UploadID)
}

// uploadPart sends one part and returns its element of the completion.
func (s *testServer) uploadPart(t testing.TB, upload string, number int, body string) string {
	t.Helper()
	got := s.do(t, "PUT", fmt.Sprintf("%s&partNumber=%d", upload, number), body)
	got.wantStatus(t, 200)
	etag := got.header.Get("ETag")
	if strings.Count(etag, `"`) != 2 || len(etag) < 3 || got.body != "" {
		t.Fatalf("UploadPart answers ETag %q, body %q", etag, got.body)
	}
	return partXML(number, etag)
}

func partXML(number int, etag string) string {
	return fmt.Sprintf("<Part><PartNumber>%d</PartNumber><ETag>%s</ETag></Part>", number, etag)
}

func completeXML(parts ...string) string {
	return `<CompleteMultipartUpload xmlns="` + s3Namespace + `">` + strings.Join(parts, "") +
		"</CompleteMultipartUpload>"
}

// uploads returns the keys that a listing of uploads names.
func (s *testServer) uploads(t testing.TB, query string) string {
	t.Helper()
	got := s.do(t, "GET", "/bucket?uploads"+query, "")
	got.wantStatus(t, 200)
	var body listUploadsBody
	if err := xml.Unmarshal([]byte(got.body), &body); err != nil {
		t.Fatalf("body %q: %v", got.body, err)
	}
	if body.Bucket != "bucket" || body.IsTruncated {
		t.Errorf("ListMultipartUploads = %+v", body)
	}
	keys := make([]string, 0, len(body.Uploads))
	for _, upload := range body.Uploads {
		if upload.UploadID == "" || upload.Initiated == "" {
			t.Errorf("listed upload = %+v", upload)
		}
		keys = append(keys, upload.Key)
	}
	return strings.Join(keys, " ")
}

func TestMultipart(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		openBucket(t, m)
		srv := multipartServer(t, m)
		const path = "/bucket/dir/a%20b"

		t.Run("complete", func(t *testing.T) {
			upload := srv.createUpload(t, path, "Content-Type", "text/plain", "x-amz-meta-Color", "blue")
			srv.uploadPart(t, upload, 1, "replaced below")
			parts := completeXML(srv.uploadPart(t, upload, 1, bigPart), srv.uploadPart(t, upload, 3, "tail"))
			srv.do(t, "GET", path, "").wantError(t, 404, "NoSuchKey")

			got := srv.do(t, "POST", upload, parts)
			got.wantStatus(t, 200)
			var body completeBody
			if err := xml.Unmarshal([]byte(got.body), &body); err != nil {
				t.Fatalf("body %q: %v", got.body, err)
			}
			stored := srv.putWantObject(t, path, bigPart+"tail")
			if body.Bucket != "bucket" || body.Key != "dir/a b" || body.Location != path ||
				body.ETag == "" || body.ETag != stored.header.Get("ETag") {
				t.Errorf("CompleteMultipartUpload = %+v, the object has ETag %q", body, stored.header.Get("ETag"))
			}
			if stored.header.Get("Content-Type") != "text/plain" || stored.header.Get("X-Amz-Meta-Color") != "blue" {
				t.Errorf("stored headers = %v", stored.header)
			}
			srv.do(t, "POST", upload, parts).wantError(t, 404, "NoSuchUpload")
		})

		t.Run("abort", func(t *testing.T) {
			upload := srv.createUpload(t, "/bucket/aborted")
			part := srv.uploadPart(t, upload, 1, "x")
			srv.do(t, "DELETE", upload, "", "If-Match", "*").wantError(t, 501, "NotImplemented")
			srv.do(t, "DELETE", upload, "", "x-amz-if-match-initiated-time", "x").wantError(t, 501, "NotImplemented")
			srv.do(t, "DELETE", upload, "").wantStatus(t, 204)
			srv.do(t, "DELETE", upload, "").wantError(t, 404, "NoSuchUpload")
			srv.do(t, "PUT", upload+"&partNumber=2", "x").wantError(t, 404, "NoSuchUpload")
			srv.do(t, "POST", upload, completeXML(part)).wantError(t, 404, "NoSuchUpload")
			srv.do(t, "GET", "/bucket/aborted", "").wantError(t, 404, "NoSuchKey")
		})

		t.Run("wrong parts", func(t *testing.T) {
			upload := srv.createUpload(t, "/bucket/wrong")
			one, two := srv.uploadPart(t, upload, 1, "small"), srv.uploadPart(t, upload, 2, "tail")
			for name, tc := range map[string]struct{ body, code string }{
				"other tag":      {completeXML(partXML(1, `"0"`)), "InvalidPart"},
				"not uploaded":   {completeXML(partXML(3, `"0"`)), "InvalidPart"},
				"small part":     {completeXML(one, two), "EntityTooSmall"},
				"out of order":   {completeXML(two, one), "InvalidPartOrder"},
				"twice":          {completeXML(one, one), "InvalidPartOrder"},
				"number 0":       {completeXML(partXML(0, `"0"`)), "InvalidArgument"},
				"no parts":       {completeXML(), "MalformedXML"},
				"no document":    {"", "MalformedXML"},
				"other document": {"<Delete/>", "MalformedXML"},
				"no number":      {completeXML("<Part><ETag>x</ETag></Part>"), "MalformedXML"},
				"no tag":         {completeXML("<Part><PartNumber>1</PartNumber></Part>"), "MalformedXML"},
				"bad number":     {completeXML("<Part><PartNumber>x</PartNumber><ETag>x</ETag></Part>"), "MalformedXML"},
				"too many parts": {completeXML(strings.Repeat(one, common.MaxParts+1)), "MalformedXML"},
				"too long":       {completeXML(one, strings.Repeat(" ", maxCompleteBody)), "MalformedXML"},
			} {
				t.Run(name, func(t *testing.T) {
					srv.do(t, "POST", upload, tc.body).wantError(t, 400, tc.code)
				})
			}
			srv.do(t, "POST", upload, completeXML(strings.Replace(one, "</Part>", "<New>x</New></Part>", 1))).
				wantError(t, 501, "NotImplemented")
			for _, name := range []string{"ChecksumSHA1", "ChecksumMD5"} {
				field := "<" + name + ">x</" + name + "></Part>"
				got := srv.do(t, "POST", upload, completeXML(strings.Replace(one, "</Part>", field, 1)))
				got.wantError(t, 400, "InvalidRequest")
				if !strings.Contains(got.body, name) {
					t.Errorf("the answer does not name %s: %s", name, got.body)
				}
			}
			srv.do(t, "POST", upload, completeXML(one)+completeXML(two)).wantError(t, 400, "MalformedXML")
			srv.do(t, "GET", "/bucket/wrong", "").wantError(t, 404, "NoSuchKey")
			// None of these ended the upload.
			srv.do(t, "POST", upload, completeXML(one)).wantStatus(t, 200)
			srv.putWantObject(t, "/bucket/wrong", "small")
		})

		t.Run("unknown upload", func(t *testing.T) {
			for _, upload := range []string{"/bucket/key?uploadId=none", "/bucket/key?uploadId=", "/bucket/key?uploadId=../x"} {
				srv.do(t, "PUT", upload+"&partNumber=1", "x").wantError(t, 404, "NoSuchUpload")
				srv.do(t, "POST", upload, completeXML(partXML(1, `"0"`))).wantError(t, 404, "NoSuchUpload")
				srv.do(t, "DELETE", upload, "").wantError(t, 404, "NoSuchUpload")
			}
			// An upload belongs to its key.
			_, id, _ := strings.Cut(srv.createUpload(t, "/bucket/mine"), "?")
			srv.do(t, "PUT", "/bucket/other?partNumber=1&"+id, "x").wantError(t, 404, "NoSuchUpload")
			srv.do(t, "DELETE", "/bucket/mine?"+id, "").wantStatus(t, 204)
		})

		t.Run("refused", func(t *testing.T) {
			srv.do(t, "POST", "/no-bucket/key?uploads", "").wantError(t, 404, "NoSuchBucket")
			srv.do(t, "POST", "/bucket/a//b?uploads", "").wantError(t, 400, "InvalidArgument")
			srv.do(t, "PUT", "/bucket/a//b?partNumber=1&uploadId=x", "x").wantError(t, 400, "InvalidArgument")
			srv.do(t, "POST", "/bucket/key?uploads", "", "x-amz-meta-"+markerFields[0], "v").
				wantError(t, 400, "InvalidArgument")
			for _, header := range [][2]string{
				{"If-None-Match", "*"}, {"x-amz-tagging", "a=b"}, {"x-amz-storage-class", "GLACIER"},
				{"x-amz-checksum-algorithm", "SHA512"}, {"x-amz-checksum-type", "FULL_OBJECT"},
				{"x-amz-checksum-crc32", "AAAAAA=="},
			} {
				srv.do(t, "POST", "/bucket/key?uploads", "", header[0], header[1]).wantError(t, 501, "NotImplemented")
			}
			if got := srv.uploads(t, ""); got != "" {
				t.Errorf("uploads %q are left", got)
			}
		})
	})
}

func TestMultipartPart(t *testing.T) {
	const crc = "x-amz-checksum-crc32"
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		openBucket(t, m)
		srv := multipartServer(t, m)
		upload := srv.createUpload(t, "/bucket/key", "x-amz-checksum-algorithm", "CRC32")
		part := upload + "&partNumber=1"

		send := func(payload, body string, length int64) response {
			return srv.putDirect(t.Context(), t, part, payload, strings.NewReader(body), length)
		}
		send(putDigest("abc"), "abc", -1).wantError(t, 411, "MissingContentLength")
		send("STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "abc", 3).wantError(t, 411, "MissingContentLength")
		send(putDigest("abd"), "abc", 3).wantError(t, 400, "XAmzContentSHA256Mismatch")
		send(putUnsigned, "abc", 4).wantError(t, 400, "IncompleteBody")
		send(putUnsigned, "abc", 2).wantError(t, 400, "EntityTooLarge")
		srv.do(t, "PUT", part, bigPart+"x").wantError(t, 400, "EntityTooLarge")
		srv.do(t, "PUT", part, "abc", crc, "AAAAAA==").wantError(t, 400, "BadDigest")
		srv.putChunked(t, part, "abc", crc, "AAAAAA==").wantError(t, 400, "BadDigest")
		srv.do(t, "PUT", part, "", crc, "AAAAAQ==").wantError(t, 400, "BadDigest")
		for _, number := range []string{"0", "-1", "+1", "x", "", "10001"} {
			srv.do(t, "PUT", upload+"&partNumber="+url.QueryEscape(number), "abc").wantError(t, 400, "InvalidArgument")
		}
		for _, header := range [][2]string{
			{"If-None-Match", "*"}, {"x-amz-copy-source", "/bucket/other"},
			{"x-amz-meta-color", "blue"}, {"x-amz-storage-class", "STANDARD"}, {"x-amz-checksum-sha512", "x"},
		} {
			srv.do(t, "PUT", part, "abc", header[0], header[1]).wantError(t, 501, "NotImplemented")
		}
		// None of them left a part behind.
		srv.do(t, "POST", upload, completeXML(partXML(1, `"`+putDigest("abc")+`"`))).wantError(t, 400, "InvalidPart")

		const sum = "NSRBwg==" // of "abc"
		got := srv.putChunked(t, part, "abc", crc, sum)
		got.wantStatus(t, 200)
		if got.header.Get(crc) != sum {
			t.Errorf("the part answers checksum %q", got.header.Get(crc))
		}
		// A client repeats here the checksum of the part.
		done := strings.Replace(partXML(1, got.header.Get("ETag")), "</Part>",
			"<ChecksumCRC32>"+sum+"</ChecksumCRC32></Part>", 1)
		srv.do(t, "POST", upload, completeXML(done)).wantStatus(t, 200)
		srv.putWantObject(t, "/bucket/key", "abc")
	})
}

func TestConditionalCompleteIsRefused(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		openBucket(t, m)
		srv := multipartServer(t, m)
		upload := srv.createUpload(t, "/bucket/key")
		parts := completeXML(srv.uploadPart(t, upload, 1, "x"))
		for _, header := range [][2]string{
			{"If-None-Match", "*"}, {"If-None-Match", `"tag"`}, {"If-None-Match", ""}, {"If-Match", `"tag"`},
			{"If-Modified-Since", "x"}, {"If-Unmodified-Since", "x"},
			{"x-amz-mp-object-size", "1"}, {"x-amz-checksum-crc32", "AAAAAA=="}, {"x-amz-checksum-type", "FULL_OBJECT"},
		} {
			srv.do(t, "POST", upload, parts, header[0], header[1]).wantError(t, 501, "NotImplemented")
			srv.do(t, "GET", "/bucket/key", "").wantError(t, 404, "NoSuchKey")
		}
		srv.do(t, "POST", upload, parts).wantStatus(t, 200)
	})
}

// A store may take smaller parts than this server.
func TestMultipartPartTooLarge(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/bucket/key", nil)
	if got := toAPIError(r, fmt.Errorf("store: %w", common.ErrPartTooLarge)); got != errEntityTooLarge {
		t.Errorf("ErrPartTooLarge is reported as %v", got)
	}
}

func TestMultipartUnsupportedStore(t *testing.T) {
	srv := multipartServer(t, &putManager{store: &putStore{}})
	for _, call := range [][3]string{
		{"POST", "/bucket/key?uploads", ""},
		{"PUT", "/bucket/key?uploadId=1&partNumber=1", "x"},
		{"POST", "/bucket/key?uploadId=1", completeXML(partXML(1, `"0"`))},
		{"DELETE", "/bucket/key?uploadId=1", ""},
		{"GET", "/bucket?uploads", ""},
	} {
		srv.do(t, call[0], call[1], call[2]).wantError(t, 501, "NotImplemented")
	}
}

func TestListMultipartUploads(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		openBucket(t, m)
		srv := multipartServer(t, m)
		if got := srv.uploads(t, ""); got != "" {
			t.Errorf("empty bucket lists %q", got)
		}
		for _, key := range []string{"b", "a/2", "a/1", "a/1"} {
			srv.createUpload(t, "/bucket/"+key)
		}
		for query, want := range map[string]string{
			"":                              "a/1 a/1 a/2 b",
			"&prefix=a/":                    "a/1 a/1 a/2",
			"&prefix=c":                     "",
			"&delimiter=&key-marker=":       "a/1 a/1 a/2 b",
			"&upload-id-marker=&prefix=a/2": "a/2",
		} {
			if got := srv.uploads(t, query); got != want {
				t.Errorf("uploads%s = %q, want %q", query, got, want)
			}
		}
		for _, query := range []string{
			"delimiter=/", "key-marker=a", "upload-id-marker=x", "max-uploads=1",
		} {
			srv.do(t, "GET", "/bucket?uploads&"+query, "").wantError(t, 501, "NotImplemented")
		}
		srv.do(t, "GET", "/bucket?uploads&prefix="+strings.Repeat("a", server.MaxKeyLength+1), "").
			wantError(t, 400, "InvalidArgument")
		srv.do(t, "GET", "/no-bucket?uploads", "").wantError(t, 404, "NoSuchBucket")

		// An upload is no object, and who may not list the bucket sees neither.
		if got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2", "")); got.entries() != "" {
			t.Errorf("the bucket lists %q", got.entries())
		}
		denied := newServer(t, m, func(c *Config) { c.Authorizer = adapters.NewRBACAuthorizer(nil) })
		got := denied.do(t, http.MethodGet, "/bucket?uploads", "")
		got.wantError(t, 403, "AccessDenied")
		if strings.Contains(got.body, "a/1") {
			t.Errorf("the refusal names an upload: %q", got.body)
		}
	})
}
