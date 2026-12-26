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
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	signerv2 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	credentialsv1 "github.com/aws/aws-sdk-go/aws/credentials"
	signerv1 "github.com/aws/aws-sdk-go/aws/signer/v4"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

var signTime = time.Date(2026, time.March, 4, 12, 30, 0, 0, time.UTC)

// signRequest describes a request to sign. The zero value of a field means the
// usual value.
type signRequest struct {
	method  string
	url     string
	body    string
	header  http.Header
	payload string // x-amz-content-sha256; empty means the digest of body
	region  string
	service string
	secret  string
	at      time.Time
	expires int
}

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (s signRequest) build(t testing.TB) *http.Request {
	t.Helper()
	target := or(s.url, "http://localhost:9000/bucket/key?versionId=1")
	r, err := http.NewRequestWithContext(t.Context(), or(s.method, http.MethodGet), target, strings.NewReader(s.body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	for name, values := range s.header {
		r.Header[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
	return r
}

func (s signRequest) time() time.Time {
	if s.at.IsZero() {
		return signTime
	}
	return s.at
}

// v2 signs with aws-sdk-go-v2.
func (s signRequest) v2(t testing.TB) *http.Request {
	t.Helper()
	r := s.build(t)
	payload := or(s.payload, digestHex(s.body))
	r.Header.Set("X-Amz-Content-Sha256", payload)
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: or(s.secret, docSecret)}
	err := signerv2.NewSigner(rawPathV2).SignHTTP(t.Context(), creds, r, payload,
		or(s.service, "s3"), or(s.region, testRegion), s.time())
	if err != nil {
		t.Fatalf("SignHTTP: %v", err)
	}
	return sent(t, r)
}

func (s signRequest) presignV2(t testing.TB) *http.Request {
	t.Helper()
	r := s.build(t)
	query := r.URL.Query()
	query.Set("X-Amz-Expires", strconv.Itoa(s.expires))
	r.URL.RawQuery = query.Encode()
	creds := aws.Credentials{AccessKeyID: testAccessKey, SecretAccessKey: or(s.secret, docSecret)}
	uri, header, err := signerv2.NewSigner(rawPathV2).PresignHTTP(t.Context(), creds, r,
		or(s.payload, "UNSIGNED-PAYLOAD"), or(s.service, "s3"), or(s.region, testRegion), s.time())
	if err != nil {
		t.Fatalf("PresignHTTP: %v", err)
	}
	return s.presigned(t, uri, header)
}

func (s signRequest) v1(t testing.TB) *http.Request {
	t.Helper()
	r := s.build(t)
	_, err := signerV1().Sign(r, strings.NewReader(s.body), "s3", testRegion, s.time())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return sent(t, r)
}

func (s signRequest) presignV1(t testing.TB) *http.Request {
	t.Helper()
	r := s.build(t)
	header, err := signerV1().Presign(r, nil, "s3", testRegion, time.Duration(s.expires)*time.Second, s.time())
	if err != nil {
		t.Fatalf("Presign: %v", err)
	}
	if r.Host != "" {
		// This signer leaves the signed host on the request only.
		header = header.Clone()
		if header == nil {
			header = http.Header{}
		}
		header.Set("Host", r.Host)
	}
	return s.presigned(t, r.URL.String(), header)
}

// presigned is the request a holder of the URL makes.
func (s signRequest) presigned(t testing.TB, uri string, header http.Header) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), or(s.method, http.MethodGet), uri, strings.NewReader(s.body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	for name, values := range header {
		switch http.CanonicalHeaderKey(name) {
		case "Host":
			// The signers leave out a default port, and the holder has to send
			// the host that was signed.
			r.Host = values[0]
		case "Content-Length":
		default:
			r.Header[http.CanonicalHeaderKey(name)] = values
		}
	}
	return sent(t, r)
}

func rawPathV2(o *signerv2.SignerOptions) { o.DisableURIPathEscaping = true }

func signerV1() *signerv1.Signer {
	return signerv1.NewSigner(credentialsv1.NewStaticCredentials(testAccessKey, docSecret, ""),
		func(s *signerv1.Signer) { s.DisableURIPathEscaping = true })
}

// sent writes a client request to the wire and parses it as a server does.
func sent(t testing.TB, r *http.Request) *http.Request {
	t.Helper()
	var wire bytes.Buffer
	if err := r.Write(&wire); err != nil {
		t.Fatalf("write request: %v", err)
	}
	got, err := http.ReadRequest(bufio.NewReader(&wire))
	if err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}
	return got
}

// TestVerifyAgainstSDKSigner verifies what the signers of both AWS SDKs make,
// in the header and in the presigned form.
func TestVerifyAgainstSDKSigner(t *testing.T) {
	const base = "http://localhost:9000"
	requests := []struct {
		name string
		req  signRequest
		path string
	}{
		{name: "plain get", req: signRequest{url: base + "/bucket/key"}, path: "/bucket/key"},
		{name: "root", req: signRequest{url: base + "/"}, path: "/"},
		{name: "default port", req: signRequest{url: "http://s3.example.com:80/bucket/key"}, path: "/bucket/key"},
		{
			name: "encoded path", path: "/bucket/a b+c$d&e=f:g@h,i;j(k)!'*~é%2F",
			req: signRequest{url: base + "/bucket/a%20b%2Bc%24d%26e%3Df%3Ag%40h%2Ci%3Bj%28k%29%21%27%2A~%C3%A9%252F"},
		},
		{name: "path that cleaning would change", req: signRequest{url: base + "/bucket/a//b/../c/./"}, path: "/bucket/a//b/../c/./"},
		{
			name: "query", path: "/bucket",
			req: signRequest{url: base + "/bucket?prefix=a%20b%2Bc%2F&list-type=2&delimiter=%2F&uploads&x=2&x=1&x-id=%C3%A9"},
		},
		{
			name: "put with headers", path: "/bucket/key",
			req: signRequest{
				method: http.MethodPut, url: base + "/bucket/key", body: "some content",
				header: http.Header{
					"Content-Type": {"text/plain"}, "X-Amz-Meta-Note": {"  two   spaces  "}, "X-Amz-Meta-List": {"a", "b"},
				},
			},
		},
		{name: "empty put", req: signRequest{method: http.MethodPut, url: base + "/bucket/key"}, path: "/bucket/key"},
	}
	forms := []struct {
		name    string
		sign    func(signRequest, testing.TB) *http.Request
		expires int
	}{
		{name: "v1 header", sign: signRequest.v1},
		{name: "v2 header", sign: signRequest.v2},
		{name: "v1 presigned", sign: signRequest.presignV1, expires: 900},
		{name: "v2 presigned", sign: signRequest.presignV2, expires: 900},
	}
	for _, tt := range requests {
		for _, form := range forms {
			t.Run(tt.name+"/"+form.name, func(t *testing.T) {
				tt.req.expires = form.expires
				r := form.sign(tt.req, t)
				r.TLS = &tls.ConnectionState{}
				if r.URL.Path != tt.path {
					t.Fatalf("path on the wire = %q, want %q", r.URL.Path, tt.path)
				}
				res, err := newVerifier(t, signTime.Add(time.Minute)).Verify(r)
				if err != nil {
					t.Fatalf("Verify: %v", err)
				}
				if got := readAll(t, res); string(got) != tt.req.body {
					t.Errorf("body = %q, want %q", got, tt.req.body)
				}
			})
		}
	}

	t.Run("unsigned streaming payload", func(t *testing.T) {
		wire := "5\r\nhello\r\n0\r\nx-amz-checksum-crc32c:mnG7TA==\r\n\r\n"
		r := signRequest{
			method: http.MethodPut, url: "https://localhost:9000/bucket/key", body: wire, payload: payloadStreamingUnsigned,
			header: http.Header{
				"Content-Encoding": {"aws-chunked"}, "X-Amz-Decoded-Content-Length": {"5"},
				"X-Amz-Trailer": {"x-amz-checksum-crc32c"},
			},
		}.v2(t)
		r.TLS = &tls.ConnectionState{}
		res, err := newVerifier(t, signTime).Verify(r)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if got := readAll(t, res); string(got) != "hello" || res.ContentLength != 5 {
			t.Errorf("body = %q, length %d", got, res.ContentLength)
		}
		if got := res.Trailer.Get("x-amz-checksum-crc32c"); got != "mnG7TA==" {
			t.Errorf("trailer = %q", got)
		}
	})
}

// editAuth rewrites the Authorization header.
func editAuth(old, replacement string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set("Authorization", strings.Replace(r.Header.Get("Authorization"), old, replacement, 1))
	}
}

// editQuery rewrites the raw query.
func editQuery(old, replacement string) func(*http.Request) {
	return func(r *http.Request) { r.URL.RawQuery = strings.Replace(r.URL.RawQuery, old, replacement, 1) }
}

func setHeader(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

func addHeader(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Add(name, value) }
}

// TestVerifyRefuses changes one thing in a request that verifies.
func TestVerifyRefuses(t *testing.T) {
	put := signRequest{method: http.MethodPut, body: "content", header: http.Header{"X-Amz-Meta-A": {"1"}}}
	unsigned := put
	unsigned.payload = payloadUnsigned
	get := signRequest{expires: 900}
	with := func(s signRequest, change func(*signRequest)) signRequest {
		change(&s)
		return s
	}

	tests := []struct {
		name    string
		req     signRequest
		presign bool
		change  func(*http.Request)
		verify  func(*Verifier)
		now     time.Duration // after the time of signing
		plain   bool          // the request arrives without TLS
		want    error         // nil: the request is accepted
	}{
		{name: "unchanged", req: put},
		{name: "unchanged presigned", req: get, presign: true},

		{name: "method", req: put, change: func(r *http.Request) { r.Method = http.MethodPost }, want: ErrSignatureMismatch},
		{name: "path", req: put, change: func(r *http.Request) { r.URL.Path = "/bucket/other" }, want: ErrSignatureMismatch},
		{name: "path with a second slash", req: put, change: func(r *http.Request) { r.URL.Path = "/bucket//key" }, want: ErrSignatureMismatch},
		{name: "query value", req: put, change: editQuery("versionId=1", "versionId=2"), want: ErrSignatureMismatch},
		{name: "query added", req: put, change: editQuery("versionId", "acl&versionId"), want: ErrSignatureMismatch},
		{name: "query encoding", req: put, change: editQuery("versionId=1", "versionId=%zz"), want: ErrMalformedAuthentication},
		{name: "query name encoding", req: put, change: editQuery("versionId", "%zz"), want: ErrMalformedAuthentication},
		{name: "header value", req: put, change: setHeader("X-Amz-Meta-A", "2"), want: ErrSignatureMismatch},
		{name: "header repeated", req: put, change: addHeader("X-Amz-Meta-A", "2"), want: ErrSignatureMismatch},
		{name: "signed header removed", req: put, change: func(r *http.Request) { r.Header.Del("X-Amz-Meta-A") }, want: ErrSignatureMismatch},
		{name: "host", req: put, change: func(r *http.Request) { r.Host = "other:9000" }, want: ErrSignatureMismatch},
		{name: "length", req: put, change: func(r *http.Request) { r.ContentLength++ }, want: ErrSignatureMismatch},
		{name: "body", req: put, change: func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("CONTENT")) }, want: ErrPayloadMismatch},
		{name: "body cut", req: put, change: func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("cont")) }, want: ErrIncompleteBody},
		{
			name: "digest of a body that is not there", want: ErrPayloadMismatch,
			req: with(get, func(s *signRequest) { s.payload = digestHex("content") }),
		},
		{name: "date", req: put, change: setHeader("X-Amz-Date", "20260304T123100Z"), want: ErrSignatureMismatch},

		{name: "region", req: with(put, func(s *signRequest) { s.region = "eu-west-1" }), want: ErrInvalidScope},
		{name: "service", req: with(put, func(s *signRequest) { s.service = "sts" }), want: ErrInvalidScope},
		{name: "terminator", req: put, change: editAuth("aws4_request", "aws5_request"), want: ErrInvalidScope},
		{
			name: "date of another day", change: setHeader("X-Amz-Date", "20260305T000100Z"), now: 2 * time.Minute, want: ErrInvalidScope,
			req: with(put, func(s *signRequest) { s.at = time.Date(2026, time.March, 4, 23, 59, 0, 0, time.UTC) }),
		},

		{name: "unsigned amz header", req: put, change: setHeader("X-Amz-Acl", "public-read"), want: ErrUnsignedHeader},
		{name: "unsigned amz header presigned", req: get, presign: true, change: setHeader("X-Amz-Acl", "public-read"), want: ErrUnsignedHeader},
		{name: "unsigned host", req: put, change: editAuth("host;", ""), want: ErrUnsignedHeader},
		{name: "other unsigned header", req: put, change: setHeader("X-Forwarded-For", "192.0.2.1")},

		{name: "skew at the limit, late", req: put, now: MaxClockSkew},
		{name: "skew past the limit, late", req: put, now: MaxClockSkew + time.Second, want: ErrRequestTimeTooSkewed},
		{name: "skew at the limit, early", req: put, now: -MaxClockSkew},
		{name: "skew past the limit, early", req: put, now: -MaxClockSkew - time.Second, want: ErrRequestTimeTooSkewed},
		{name: "presign at its expiry", req: get, presign: true, now: 900 * time.Second},
		{name: "presign past its expiry", req: get, presign: true, now: 901 * time.Second, want: ErrRequestExpired},
		{
			name: "presign older than the skew", presign: true, now: 7 * 24 * time.Hour,
			req: with(get, func(s *signRequest) { s.expires = 604800 }),
		},
		{name: "presign from the future", req: get, presign: true, now: -MaxClockSkew - time.Second, want: ErrRequestTimeTooSkewed},
		{name: "expiry of zero", req: with(get, func(s *signRequest) { s.expires = 0 }), presign: true, want: ErrMalformedAuthentication},
		{name: "expiry too long", req: with(get, func(s *signRequest) { s.expires = 604801 }), presign: true, want: ErrMalformedAuthentication},
		{name: "expiry changed", req: get, presign: true, change: editQuery("X-Amz-Expires=900", "X-Amz-Expires=901"), want: ErrSignatureMismatch},
		{name: "expiry missing", req: get, presign: true, change: editQuery("X-Amz-Expires=900", ""), want: ErrMalformedAuthentication},

		{name: "no authentication", req: put, change: func(r *http.Request) { r.Header.Del("Authorization") }, want: ErrMissingAuthentication},
		{name: "both forms", req: get, presign: true, change: setHeader("Authorization", "AWS4-HMAC-SHA256 x=y"), want: ErrAmbiguousAuthentication},
		{name: "signature in query as well", req: put, change: editQuery("versionId", "X-Amz-Signature=1&versionId"), want: ErrAmbiguousAuthentication},
		{name: "two authorization headers", req: put, change: addHeader("Authorization", "Bearer x"), want: ErrAmbiguousAuthentication},
		{name: "two dates", req: put, change: addHeader("X-Amz-Date", "20260304T123000Z"), want: ErrAmbiguousAuthentication},
		{name: "two payload digests", req: put, change: addHeader("X-Amz-Content-Sha256", payloadUnsigned), want: ErrAmbiguousAuthentication},
		{name: "authorization parameter repeated", req: put, change: editAuth("Signature=", "Signature=1, Signature="), want: ErrAmbiguousAuthentication},
		{name: "query parameter repeated", req: get, presign: true, change: editQuery("X-Amz-Expires=900", "X-Amz-Expires=900&X-Amz-Expires=900"), want: ErrAmbiguousAuthentication},
		{name: "query parameter repeated in another case", req: get, presign: true, change: editQuery("X-Amz-Expires=900", "X-Amz-Expires=900&x-amz-expires=9"), want: ErrAmbiguousAuthentication},

		{name: "other scheme", req: put, change: setHeader("Authorization", "Bearer token"), want: ErrMalformedAuthentication},
		{name: "scheme only", req: put, change: setHeader("Authorization", "AWS4-HMAC-SHA256"), want: ErrMalformedAuthentication},
		{name: "unknown authorization parameter", req: put, change: editAuth("Signature=", "Extra=1, Signature="), want: ErrMalformedAuthentication},
		{name: "credential too short", req: put, change: editAuth("Credential="+testAccessKey+"/", "Credential="), want: ErrMalformedAuthentication},
		{name: "credential without key", req: put, change: editAuth("Credential="+testAccessKey, "Credential="), want: ErrMalformedAuthentication},
		{name: "signature too short", req: put, change: editAuth("Signature=", "Signature=ab, x"), want: ErrMalformedAuthentication},
		{name: "signature not hexadecimal", req: put, change: func(r *http.Request) {
			auth := r.Header.Get("Authorization")
			r.Header.Set("Authorization", auth[:len(auth)-1]+"g")
		}, want: ErrMalformedAuthentication},
		{name: "signed headers in upper case", req: put, change: editAuth("host;", "Host;"), want: ErrMalformedAuthentication},
		{name: "signed headers not sorted", req: put, change: editAuth("host;", "zzz;host;"), want: ErrMalformedAuthentication},
		{name: "signed header repeated", req: put, change: editAuth("host;", "host;host;"), want: ErrMalformedAuthentication},
		{name: "no signed headers", req: get, presign: true, change: editQuery("X-Amz-SignedHeaders", "x"), want: ErrMalformedAuthentication},
		{name: "date missing", req: put, change: func(r *http.Request) { r.Header.Del("X-Amz-Date") }, want: ErrMalformedAuthentication},
		{name: "date with a fraction", req: put, change: setHeader("X-Amz-Date", "20260304T123000.5Z"), want: ErrMalformedAuthentication},
		{name: "date that does not exist", req: put, change: setHeader("X-Amz-Date", "20260231T123000Z"), want: ErrMalformedAuthentication},

		{name: "other secret", req: with(put, func(s *signRequest) { s.secret = "another-secret-key-of-some-length" }), want: ErrSignatureMismatch},
		{name: "unknown access key", req: put, change: editAuth(testAccessKey, "nobody"), want: ErrUnknownAccessKey},
		{name: "session token", req: put, change: setHeader("X-Amz-Security-Token", "token"), want: ErrSessionToken},
		{name: "session token in query", req: get, presign: true, change: editQuery("versionId", "X-Amz-Security-Token=t&versionId"), want: ErrSessionToken},
		{name: "version 4A", req: put, change: editAuth("AWS4-HMAC-SHA256", "AWS4-ECDSA-P256-SHA256"), want: ErrNotImplemented},
		{name: "version 4A presigned", req: get, presign: true, change: editQuery("AWS4-HMAC-SHA256", "AWS4-ECDSA-P256-SHA256"), want: ErrNotImplemented},
		{name: "version 4A chunks", req: with(put, func(s *signRequest) { s.payload = payloadStreamingV4A }), want: ErrNotImplemented},

		{name: "payload mode missing", req: put, change: func(r *http.Request) { r.Header.Del("X-Amz-Content-Sha256") }, want: ErrInvalidPayloadMode},
		{name: "payload mode unknown", req: with(put, func(s *signRequest) { s.payload = "STREAMING-PAYLOAD" }), want: ErrInvalidPayloadMode},
		{name: "payload mode twice", req: get, presign: true, change: func(r *http.Request) {
			r.Header.Set("X-Amz-Content-Sha256", payloadUnsigned)
			r.URL.RawQuery += "&X-Amz-Content-Sha256=UNSIGNED-PAYLOAD"
		}, want: ErrAmbiguousAuthentication},
		{name: "streamed payload without length", req: with(put, func(s *signRequest) { s.payload = payloadStreaming }), want: ErrMissingDecodedLength},
		{name: "unsigned payload with TLS", req: unsigned},
		{name: "unsigned payload without TLS", req: unsigned, plain: true, want: ErrInsecurePayload},
		{name: "unsigned payload, TLS ends in front", req: unsigned, plain: true, verify: func(v *Verifier) { v.TLSTerminated = true }},
		{
			name: "unsigned chunks without TLS", plain: true, want: ErrInsecurePayload,
			req: with(put, func(s *signRequest) { s.payload = payloadStreamingUnsigned }),
		},
		{name: "presigned without TLS", req: get, presign: true, plain: true, want: ErrInsecurePayload},

		{name: "no resolver", req: put, verify: func(v *Verifier) { v.Keys = nil }, want: ErrMisconfigured},
		{name: "no region", req: put, verify: func(v *Verifier) { v.Region = "" }, want: ErrMisconfigured},
		{name: "real clock", req: put, verify: func(v *Verifier) { v.Now = nil }, want: ErrRequestTimeTooSkewed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sign := tt.req.v2
			if tt.presign {
				sign = tt.req.presignV2
			}
			r := sign(t)
			if !tt.plain {
				r.TLS = &tls.ConnectionState{}
			}
			if tt.change != nil {
				tt.change(r)
			}
			v := newVerifier(t, tt.req.time().Add(tt.now))
			if tt.verify != nil {
				tt.verify(v)
			}
			res, err := v.Verify(r)
			if err == nil {
				_, err = io.ReadAll(res.Body)
			} else if res != nil {
				t.Error("a result came with the error")
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), docSecret) {
				t.Error("the error carries the secret")
			}
		})
	}
}

type resolverFunc func() (*adapters.Principal, enclave.ByteAccess, error)

func (f resolverFunc) ResolveAccessKey(context.Context, string) (*adapters.Principal, enclave.ByteAccess, error) {
	return f()
}

// TestVerifyResolverFailure keeps a resolver that fails, or answers with
// nothing, from letting a request through.
func TestVerifyResolverFailure(t *testing.T) {
	down := errors.New("key store is down")
	gone, err := enclave.NewMemory([]byte(docSecret))
	if err != nil {
		t.Fatal(err)
	}
	if err = gone.Destroy(); err != nil {
		t.Fatal(err)
	}
	live, err := enclave.NewMemory([]byte(docSecret))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Destroy() })
	who := &adapters.Principal{ID: "backup"}

	tests := []struct {
		name string
		keys resolverFunc
		want error
	}{
		{name: "error", keys: func() (*adapters.Principal, enclave.ByteAccess, error) { return nil, nil, down }, want: down},
		{name: "no principal", keys: func() (*adapters.Principal, enclave.ByteAccess, error) { return nil, live, nil }, want: ErrUnknownAccessKey},
		{name: "no secret", keys: func() (*adapters.Principal, enclave.ByteAccess, error) { return who, nil, nil }, want: ErrUnknownAccessKey},
		{name: "destroyed secret", keys: func() (*adapters.Principal, enclave.ByteAccess, error) { return who, gone, nil }, want: enclave.ErrEnclaveDestroyed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := &Verifier{Keys: tt.keys, Region: testRegion, Now: func() time.Time { return signTime }}
			res, err := v.Verify(signRequest{body: "content"}.v2(t))
			if !errors.Is(err, tt.want) || res != nil {
				t.Errorf("result = %v, error = %v, want %v", res, err, tt.want)
			}
		})
	}
}

// FuzzCanonicalRequest checks that no path, query or header value can move the
// lines of a canonical request, and that encoding loses nothing.
func FuzzCanonicalRequest(f *testing.F) {
	f.Add("/bucket/key", "list-type=2&prefix=a%20b", "text/plain")
	f.Add("/bucket/a//b/../c", "x=2&x=1&uploads", "  a   b ")
	f.Add("/\n/\x00é%2F+", "a=%0A&=&&b=c=d+e&%zz", "")
	f.Add("", "X-Amz-Signature=1&x-amz-signature=2&a", "a\tb")
	f.Fuzz(func(t *testing.T, path, rawQuery, value string) {
		if strings.ContainsAny(value, "\r\n") {
			t.Skip("net/http refuses such a header value")
		}
		query, err := parseQuery(rawQuery)
		if err != nil {
			return
		}
		headers := map[string][]string{"content-type": {value}, "host": {"localhost"}}
		signed := []string{"content-type", "host"}
		got, err := canonicalRequest(http.MethodGet, path, query, headers, signed, emptySHA256)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(got, "\n")
		if len(lines) != 8 {
			t.Fatalf("canonical request has %d lines: %q", len(lines), got)
		}
		if decoded, err := url.PathUnescape(lines[1]); err != nil || decoded != or(path, "/") {
			t.Errorf("path %q became %q (%v)", path, lines[1], err)
		}
		again, err := parseQuery(lines[2])
		if err != nil {
			t.Fatalf("canonical query %q does not parse: %v", lines[2], err)
		}
		if canonicalQuery(again) != lines[2] {
			t.Errorf("canonical query %q is not stable", lines[2])
		}
		if strings.Contains(lines[3], "  ") {
			t.Errorf("header value %q kept a run of spaces", lines[3])
		}
	})
}
