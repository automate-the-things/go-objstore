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
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const putStreaming = "STREAMING-UNSIGNED-PAYLOAD-TRAILER"

// putChunked sends body in one chunk, followed by a trailer.
func (s *testServer) putChunked(t testing.TB, path, body, name, value string, header ...string) response {
	t.Helper()
	framed := "0\r\n" + name + ":" + value + "\r\n\r\n"
	if body != "" {
		framed = fmt.Sprintf("%x\r\n%s\r\n", len(body), body) + framed
	}
	header = append(header, "Content-Encoding", "aws-chunked", "X-Amz-Trailer", name,
		"X-Amz-Decoded-Content-Length", strconv.Itoa(len(body)))
	return s.putDirect(t.Context(), t, path, putStreaming, strings.NewReader(framed), int64(len(framed)), header...)
}

func TestChecksums(t *testing.T) {
	const body = "123456789"
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := putServer(t, m)
		// The published check values of the algorithms, for this body.
		for name, check := range map[string]string{
			"x-amz-checksum-crc32":     "cbf43926",
			"x-amz-checksum-crc32c":    "e3069283",
			"x-amz-checksum-crc64nvme": "ae8b14860a799888",
			"x-amz-checksum-sha256":    "15e2b0d3c33891ebb0f1ef609ec419420c20e320ce94c65fbc8c3312448eb225",
		} {
			t.Run(name, func(t *testing.T) {
				raw, err := hex.DecodeString(check)
				if err != nil {
					t.Fatal(err)
				}
				right := base64.StdEncoding.EncodeToString(raw)
				raw[0] ^= 1
				wrong := base64.StdEncoding.EncodeToString(raw)

				for way, send := range map[string]func(path, value string) response{
					"header":  func(path, value string) response { return srv.do(t, "PUT", path, body, name, value) },
					"trailer": func(path, value string) response { return srv.putChunked(t, path, body, name, value) },
				} {
					key := way + "-" + name
					got := send("/bucket/"+key, right)
					got.wantStatus(t, http.StatusOK)
					if echo := got.header.Get(name); echo != right {
						t.Errorf("%s: echoed %q, want %q", way, echo, right)
					}
					srv.putWantObject(t, "/bucket/"+key, body)
					md, err := store.GetMetadata(t.Context(), key)
					if err != nil {
						t.Fatal(err)
					}
					if md.ContentEncoding != "" || len(md.Custom) != 0 {
						t.Errorf("%s: stored metadata = %+v", way, md)
					}

					send("/bucket/refused", wrong).wantError(t, 400, "BadDigest")
					send("/bucket/refused", right[:4]).wantError(t, 400, "InvalidRequest")
					send("/bucket/refused", "?").wantError(t, 400, "InvalidRequest")
					srv.do(t, "GET", "/bucket/refused", "").wantError(t, 404, "NoSuchKey")
				}
			})
		}

		srv.putChunked(t, "/bucket/empty", "", "x-amz-checksum-crc32", "AAAAAA==").wantStatus(t, 200)
		srv.putWantObject(t, "/bucket/empty", "")
		srv.putChunked(t, "/bucket/empty", "", "x-amz-checksum-crc32", "AAAAAQ==").wantError(t, 400, "BadDigest")
	})
}

func TestChecksumStatedBadly(t *testing.T) {
	const crc, right = "x-amz-checksum-crc32", "y/Q5Jg=="
	const body = "123456789"
	m := memoryManager(t)
	openBucket(t, m)
	srv := putServer(t, m)
	for name, header := range map[string][]string{
		"two algorithms":        {crc, right, "x-amz-checksum-crc32c", "4waSgw=="},
		"one twice":             {crc, right, crc, right},
		"algorithm only":        {"x-amz-sdk-checksum-algorithm", "CRC32"},
		"trailer never arrives": {"x-amz-trailer", crc},
	} {
		t.Run(name, func(t *testing.T) {
			srv.do(t, "PUT", "/bucket/key", body, header...).wantError(t, 400, "InvalidRequest")
		})
	}
	srv.putChunked(t, "/bucket/key", body, crc, right, crc, right).wantError(t, 400, "InvalidRequest")
	srv.do(t, "GET", "/bucket/key", "").wantError(t, 404, "NoSuchKey")

	srv.do(t, "PUT", "/bucket/key", body, crc, right, "x-amz-sdk-checksum-algorithm", "CRC32").wantStatus(t, 200)
}

func TestUnsupportedChecksumIsRefused(t *testing.T) {
	m := memoryManager(t)
	openBucket(t, m)
	srv := putServer(t, m)
	for _, header := range [][2]string{
		{"x-amz-checksum-sha512", "x"},
		{"x-amz-checksum-type", "FULL_OBJECT"},
		{"x-amz-sdk-checksum-algorithm", "SHA512"},
		{"x-amz-trailer", "x-amz-checksum-sha512"},
		{"x-amz-trailer", "x-amz-meta-late"},
	} {
		t.Run(header[0]+" "+header[1], func(t *testing.T) {
			srv.do(t, "PUT", "/bucket/key", "x", header[0], header[1]).wantError(t, 501, "NotImplemented")
		})
	}
	srv.putChunked(t, "/bucket/key", "x", "x-amz-checksum-sha512", "x").wantError(t, 501, "NotImplemented")

	// A trailer of HTTP itself, which a client can declare beside a length.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/bucket/key", strings.NewReader("x"))
	r.Trailer = http.Header{"X-Amz-Checksum-Crc32": nil}
	sign(t, r, aliceKey, testSecret, "x")
	w := httptest.NewRecorder()
	srv.handler.ServeHTTP(w, r)
	response{status: w.Code, body: w.Body.String()}.wantError(t, 501, "NotImplemented")

	srv.do(t, "GET", "/bucket/key", "").wantError(t, 404, "NoSuchKey")
}

func TestMD5AndSHA1AreRefusedByName(t *testing.T) {
	const md5Sum, sha1Sum = "nQTuGBq6wVRm3LwEmXkNbA==", "EfZSuMkXzTkWbpd6fVJ7kHgvXJ0="
	// What a request states, and how the answer names it.
	refused := []struct{ header, value, named string }{
		{"Content-MD5", md5Sum, "Content-MD5"},
		{"Content-MD5", "", "Content-MD5"},
		{"x-amz-checksum-sha1", sha1Sum, "x-amz-checksum-sha1"},
		{"x-amz-trailer", "x-amz-checksum-sha1", "x-amz-checksum-sha1"},
		{"x-amz-trailer", "x-amz-checksum-crc32, X-Amz-Checksum-SHA1", "x-amz-checksum-sha1"},
		{"x-amz-sdk-checksum-algorithm", "SHA1", "x-amz-sdk-checksum-algorithm"},
		{"x-amz-checksum-algorithm", "sha1", "x-amz-checksum-algorithm"},
	}
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := multipartServer(t, m)
		put(t, store, "kept", "kept", nil)
		upload := srv.createUpload(t, "/bucket/upload")
		part := srv.uploadPart(t, upload, 1, "kept")

		check := func(t *testing.T, got response, named string) {
			t.Helper()
			got.wantError(t, 400, "InvalidRequest")
			for _, want := range []string{named, "CRC32,", "CRC32C", "CRC64NVME", "SHA256"} {
				if !strings.Contains(got.body, want) {
					t.Errorf("the answer does not name %s: %s", want, got.body)
				}
			}
		}
		for call, args := range map[string][3]string{
			"create bucket":          {"PUT", "/new-bucket", ""},
			"put":                    {"PUT", "/bucket/kept", "changed"},
			"upload part":            {"PUT", upload + "&partNumber=1", "changed"},
			"create upload":          {"POST", "/bucket/new?uploads", ""},
			"complete upload":        {"POST", upload, completeXML(part)},
			"delete of several keys": {"POST", "/bucket?delete", deleteXML("kept")},
		} {
			for _, r := range refused {
				t.Run(call+" "+r.header+" "+r.value, func(t *testing.T) {
					check(t, srv.do(t, args[0], args[1], args[2], r.header, r.value), r.named)
				})
			}
		}
		for _, path := range []string{"/bucket/kept", upload + "&partNumber=1"} {
			check(t, srv.putChunked(t, path, "changed", "x-amz-checksum-sha1", sha1Sum), "x-amz-checksum-sha1")
		}

		srv.do(t, "HEAD", "/new-bucket", "").wantStatus(t, 404)
		if got := srv.uploads(t, ""); got != "upload" {
			t.Errorf("uploads = %q", got)
		}
		if got := bucketKeys(t, store); got != "kept" {
			t.Errorf("the bucket holds %q", got)
		}
		srv.putWantObject(t, "/bucket/kept", "kept")
		// The tag of the part no longer matches if a refused one replaced it.
		srv.do(t, "POST", upload, completeXML(part)).wantStatus(t, 200)
		srv.putWantObject(t, "/bucket/upload", "kept")
	})
}
