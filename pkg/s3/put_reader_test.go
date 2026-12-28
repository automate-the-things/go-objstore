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
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"
)

// TestPut_NeedsSeekableReader holds the statement of docs/servers/README.md
// that the s3 backend stores only from a reader that can seek. From a pipe,
// which is what a gRPC PutStream passes, the request carries no length and is
// signed with the hash of an empty body, so the service refuses it. The test
// server does not check either, which is why the request itself is compared.
func TestPut_NeedsSeekableReader(t *testing.T) {
	const data = "data"
	sum := sha256.Sum256([]byte(data))
	want := hex.EncodeToString(sum[:])

	for _, tls := range []bool{false, true} {
		srv := newPartServer(t, tls)
		store := signingS3(t, srv)

		if err := store.PutWithContext(t.Context(), "key", strings.NewReader(data)); err != nil {
			t.Fatalf("tls=%v: Put from a seekable reader: %v", tls, err)
		}
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write([]byte(data))
			_ = pw.Close()
		}()
		_ = store.PutWithContext(t.Context(), "key", pr)
		_ = pr.Close()

		reqs := srv.requests()
		if len(reqs) != 2 {
			t.Fatalf("tls=%v: %d requests, want 2", tls, len(reqs))
		}
		if r := reqs[0]; r.contentSHA256 != want || r.contentLength != int64(len(data)) {
			t.Errorf("tls=%v: seekable reader: hash %s, length %d", tls, r.contentSHA256, r.contentLength)
		}
		if r := reqs[1]; r.contentSHA256 == want || r.contentLength != -1 {
			t.Errorf("tls=%v: a pipe is now sent with hash %s and length %d; "+
				"correct the s3 limits in docs/servers/README.md", tls, r.contentSHA256, r.contentLength)
		}
	}
}
