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
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// A part that can be read twice carries its hash in the signature over https
// too, where the SDK would send UNSIGNED-PAYLOAD.
func TestS3_UploadPart_SeekableBodyIsSignedOverTLS(t *testing.T) {
	body := []byte("the part payload")
	srv := newPartServer(t, true)
	s := signingS3(t, srv)
	if _, err := s.UploadPart(context.Background(), "k", "upload-1", 1, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("UploadPart = %v", err)
	}
	got := srv.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests", len(got))
	}
	if !bytes.Equal(got[0].body, body) {
		t.Errorf("sent %q", got[0].body)
	}
	if got[0].contentSHA256 != sha256Hex(body) {
		t.Errorf("payload hash = %q, want the sha256 of the part", got[0].contentSHA256)
	}
}

// newUploadServer is a partServer over https that also answers the create and
// complete requests of a multipart upload.
func newUploadServer(t *testing.T) *partServer {
	t.Helper()
	p := &partServer{}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPost && q.Has("uploadId"):
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"whole"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Has("partNumber"):
			p.mu.Lock()
			p.reqs = append(p.reqs, partRecord{contentSHA256: r.Header.Get("X-Amz-Content-Sha256"), body: body})
			p.mu.Unlock()
			w.Header().Set("ETag", `"part-etag"`)
		default:
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	t.Cleanup(p.Close)
	return p
}

func TestS3_Put_MultipartPartsAreSignedOverTLS(t *testing.T) {
	data := patterned(11 << 20)
	srv := newUploadServer(t)
	s := signingS3(t, srv)
	s.multipartThreshold = 1 << 20
	s.partSize = common.MinPartSize
	if err := s.Put("big", bytes.NewReader(data)); err != nil {
		t.Fatalf("Put = %v", err)
	}
	got := srv.requests()
	if len(got) != 3 {
		t.Fatalf("%d parts, want 3", len(got))
	}
	var sent []byte
	for i, part := range got {
		if part.contentSHA256 != sha256Hex(part.body) {
			t.Errorf("part %d: payload hash = %q, want the sha256 of the part", i+1, part.contentSHA256)
		}
		sent = append(sent, part.body...)
	}
	if !bytes.Equal(sent, data) {
		t.Errorf("the parts hold %d bytes that differ from the %d written", len(sent), len(data))
	}
}
