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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// codeHashMismatch is what the service answers when the body of a request does
// not match the hash the request is signed with.
const codeHashMismatch = "XAmzContentSHA256Mismatch"

// checkingS3Server checks an upload as the service does: the body must match
// the hash the request is signed with, and the request must carry its length.
// It answers a request that breaks either with the error of the service.
func checkingS3Server(t *testing.T, tls bool) *partServer {
	t.Helper()
	p := &partServer{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		rec := partRecord{
			contentSHA256: r.Header.Get("X-Amz-Content-Sha256"),
			contentLength: r.ContentLength,
			body:          body,
		}
		p.mu.Lock()
		p.reqs = append(p.reqs, rec)
		p.mu.Unlock()

		refuse := func(status int, code string) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<Error><Code>"+code+"</Code><Message>refused</Message></Error>")
		}
		switch {
		case rec.contentSHA256 != sha256Hex(body):
			refuse(http.StatusBadRequest, codeHashMismatch)
		case rec.contentLength != int64(len(body)):
			refuse(http.StatusLengthRequired, "MissingContentLength")
		default:
			w.Header().Set("ETag", `"object-etag"`)
		}
	})
	if tls {
		p.Server = httptest.NewTLSServer(h)
	} else {
		p.Server = httptest.NewServer(h)
	}
	t.Cleanup(p.Close)
	return p
}

// TestPut_NeedsSeekableReader holds the statement of docs/servers/README.md
// that the s3 backend stores only from a reader that can seek. From a pipe,
// which is what a gRPC PutStream passes, the request carries no length and is
// signed with the hash of an empty body, so the service refuses it and the
// caller gets that error.
func TestPut_NeedsSeekableReader(t *testing.T) {
	const data = "data"

	for _, tls := range []bool{false, true} {
		t.Run(fmt.Sprintf("tls=%v", tls), func(t *testing.T) {
			srv := checkingS3Server(t, tls)
			store := signingS3(t, srv)

			if err := store.PutWithContext(t.Context(), "key", strings.NewReader(data)); err != nil {
				t.Fatalf("Put from a seekable reader: %v", err)
			}

			pr, pw := io.Pipe()
			go func() {
				_, _ = pw.Write([]byte(data))
				_ = pw.Close()
			}()
			err := store.PutWithContext(t.Context(), "key", pr)
			_ = pr.Close()
			var refused interface {
				Code() string
				StatusCode() int
			}
			if !errors.As(err, &refused) {
				t.Fatalf("Put from a pipe: error %v, want the refusal of the service; "+
					"if a pipe is now stored, correct the s3 limits in docs/servers/README.md", err)
			}
			if refused.Code() != codeHashMismatch || refused.StatusCode() != http.StatusBadRequest {
				t.Errorf("Put from a pipe: %s with status %d, want %s with status %d",
					refused.Code(), refused.StatusCode(), codeHashMismatch, http.StatusBadRequest)
			}

			reqs := srv.requests()
			if len(reqs) != 2 {
				t.Fatalf("%d requests, want 2", len(reqs))
			}
			want := []partRecord{
				{contentSHA256: sha256Hex([]byte(data)), contentLength: int64(len(data)), body: []byte(data)},
				{contentSHA256: sha256Hex(nil), contentLength: -1, body: []byte(data)},
			}
			for i, name := range []string{"seekable reader", "pipe"} {
				if !reflect.DeepEqual(reqs[i], want[i]) {
					t.Errorf("%s: request %+v, want %+v", name, reqs[i], want[i])
				}
			}
		})
	}
}
