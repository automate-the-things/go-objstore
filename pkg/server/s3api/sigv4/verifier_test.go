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

package sigv4

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

const (
	testAccessKey = "docs-example"
	testRegion    = "us-east-1"
	emptySHA256   = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	// docSecret is the sample secret of the Amazon S3 API reference. The
	// published signatures can only be reproduced with it.
	docSecret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
)

var docTime = time.Date(2013, time.May, 24, 0, 0, 0, 0, time.UTC)

type staticKeys struct {
	handle enclave.ByteAccess
}

func (k staticKeys) ResolveAccessKey(
	_ context.Context, id string,
) (*adapters.Principal, enclave.ByteAccess, error) {
	if id != testAccessKey {
		return nil, nil, fmt.Errorf("test keys: %w", ErrUnknownAccessKey)
	}
	return &adapters.Principal{ID: "backup"}, k.handle, nil
}

func newVerifier(t testing.TB, now time.Time) *Verifier {
	t.Helper()
	handle, err := enclave.NewMemory([]byte(docSecret))
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	t.Cleanup(func() { _ = handle.Destroy() })
	return &Verifier{Keys: staticKeys{handle: handle}, Region: testRegion, Now: func() time.Time { return now }}
}

// received turns the text of a request into what an http.Server would hand to
// its handler. Header lines are given without their line ends.
func received(t testing.TB, line string, headers []string, body string) *http.Request {
	t.Helper()
	text := line + " HTTP/1.1\r\n" + strings.Join(headers, "\r\n") + "\r\n\r\n" + body
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(text)))
	if err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}
	return r
}

func authorization(signedHeaders, signature string) string {
	return "Authorization: AWS4-HMAC-SHA256 Credential=" + testAccessKey + "/20130524/us-east-1/s3/aws4_request," +
		"SignedHeaders=" + signedHeaders + ",Signature=" + signature
}

func readAll(t testing.TB, res *Result) []byte {
	t.Helper()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err = res.Body.Close(); err != nil {
		t.Fatalf("close body: %v", err)
	}
	return data
}

// TestVerifyPublishedVectors runs the header examples of the Amazon S3 API
// reference. The access key identifier is not part of what the header form
// signs, so a neutral one stands in for the published one. The presigned
// example does sign it and is not here: TestVerifyAgainstSDKSigner covers that
// form.
func TestVerifyPublishedVectors(t *testing.T) {
	const host = "Host: examplebucket.s3.amazonaws.com"
	tests := []struct {
		name    string
		line    string
		headers []string
		body    string
		want    string
	}{
		{
			name: "get object",
			line: "GET /test.txt",
			headers: []string{
				host, "Range: bytes=0-9", "x-amz-content-sha256: " + emptySHA256, "x-amz-date: 20130524T000000Z",
				authorization("host;range;x-amz-content-sha256;x-amz-date",
					"f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"),
			},
		},
		{
			name: "put object",
			line: "PUT /test$file.text",
			headers: []string{
				host, "Date: Fri, 24 May 2013 00:00:00 GMT", "Content-Length: 21",
				"x-amz-content-sha256: 44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
				"x-amz-date: 20130524T000000Z", "x-amz-storage-class: REDUCED_REDUNDANCY",
				authorization("date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
					"98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"),
			},
			body: "Welcome to Amazon S3.",
			want: "Welcome to Amazon S3.",
		},
		{
			name: "get bucket lifecycle",
			line: "GET /?lifecycle",
			headers: []string{
				host, "x-amz-content-sha256: " + emptySHA256, "x-amz-date: 20130524T000000Z",
				authorization("host;x-amz-content-sha256;x-amz-date",
					"fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"),
			},
		},
		{
			name: "list objects",
			line: "GET /?max-keys=2&prefix=J",
			headers: []string{
				host, "x-amz-content-sha256: " + emptySHA256, "x-amz-date: 20130524T000000Z",
				authorization("host;x-amz-content-sha256;x-amz-date",
					"34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := newVerifier(t, docTime).Verify(received(t, tt.line, tt.headers, tt.body))
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if res.Principal == nil || res.Principal.ID != "backup" {
				t.Errorf("principal = %+v", res.Principal)
			}
			if got := readAll(t, res); !bytes.Equal(got, []byte(tt.want)) {
				t.Errorf("body = %q, want %q", got, tt.want)
			}
		})
	}
}
