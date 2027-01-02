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
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	signer "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/server/middleware"
	"github.com/jeremyhahn/go-objstore/pkg/server/s3api/sigv4"
)

const (
	testRegion = "us-test-1"
	testSecret = "a-test-secret-of-enough-bytes"
	aliceKey   = "ALICEACCESSKEY"
	bobKey     = "BOBACCESSKEY"
)

// testKeys resolves alice and bob, each in a tenant of their own.
type testKeys struct {
	secret enclave.ByteAccess
	err    error
}

func (k *testKeys) ResolveAccessKey(_ context.Context, id string) (*adapters.Principal, enclave.ByteAccess, error) {
	if k.err != nil {
		return nil, nil, k.err
	}
	switch id {
	case aliceKey:
		return &adapters.Principal{ID: "alice-id", Name: "alice", TenantID: "a"}, k.secret, nil
	case bobKey:
		return &adapters.Principal{ID: "bob-id", Name: "bob", TenantID: "b"}, k.secret, nil
	}
	return nil, nil, fmt.Errorf("lookup: %w", sigv4.ErrUnknownAccessKey)
}

type testServer struct {
	*httptest.Server
	handler *Handler
}

func newKeys(t testing.TB) *testKeys {
	t.Helper()
	secret, err := enclave.NewMemory([]byte(testSecret))
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	t.Cleanup(func() { _ = secret.Destroy() })
	return &testKeys{secret: secret}
}

func memoryManager(t testing.TB) common.BucketManager {
	t.Helper()
	m, ok := memory.New().(common.BucketManager)
	if !ok {
		t.Fatal("memory is not a BucketManager")
	}
	return m
}

// newServer serves manager to every principal. edit may change the Config.
func newServer(t testing.TB, manager common.BucketManager, edit func(*Config)) *testServer {
	t.Helper()
	cfg := Config{
		Keys:       newKeys(t),
		Authorizer: adapters.NewNoOpAuthorizer(),
		Region:     testRegion,
		Buckets: func(context.Context, *adapters.Principal) (common.BucketManager, error) {
			return manager, nil
		},
	}
	if edit != nil {
		edit(&cfg)
	}
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	srv := &testServer{Server: httptest.NewServer(h), handler: h}
	t.Cleanup(func() {
		srv.Server.Close()
		h.Close()
	})
	return srv
}

// sign signs r for the access key id with aws-sdk-go-v2.
func sign(t testing.TB, r *http.Request, id, secret, body string) {
	t.Helper()
	sum := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(sum[:])
	r.Header.Set("X-Amz-Content-Sha256", digest)
	err := signer.NewSigner(func(o *signer.SignerOptions) { o.DisableURIPathEscaping = true }).SignHTTP(
		t.Context(), aws.Credentials{AccessKeyID: id, SecretAccessKey: secret}, r, digest, "s3", testRegion, time.Now())
	if err != nil {
		t.Fatalf("SignHTTP: %v", err)
	}
}

type response struct {
	status int
	header http.Header
	length int64
	body   string
	err    error // from reading the body
}

// doAs sends a signed request. header holds name and value pairs.
func (s *testServer) doAs(t testing.TB, id, method, target, body string, header ...string) response {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, s.URL+target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	r.Header.Set("Accept-Encoding", "identity")
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	sign(t, r, id, testSecret, body)
	resp, err := s.Client().Do(r)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	return response{resp.StatusCode, resp.Header, resp.ContentLength, string(data), err}
}

func (s *testServer) do(t testing.TB, method, target, body string, header ...string) response {
	t.Helper()
	return s.doAs(t, aliceKey, method, target, body, header...)
}

// wantError checks the status and the S3 code of an error response.
func (r response) wantError(t testing.TB, status int, code string) {
	t.Helper()
	var got errorBody
	if err := xml.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatalf("status %d, body %q is not an error document: %v", r.status, r.body, err)
	}
	if r.status != status || got.Code != code {
		t.Fatalf("got %d %s, want %d %s", r.status, got.Code, status, code)
	}
}

func (r response) wantStatus(t testing.TB, status int) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status = %d, want %d; body %q", r.status, status, r.body)
	}
}

func TestNewHandlerRequiresConfig(t *testing.T) {
	full := Config{
		Keys:       newKeys(t),
		Authorizer: adapters.NewNoOpAuthorizer(),
		Region:     testRegion,
		Buckets: func(context.Context, *adapters.Principal) (common.BucketManager, error) {
			return nil, nil
		},
	}
	if _, err := NewHandler(full); err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	for want, clear := range map[error]func(*Config){
		ErrKeysRequired:       func(c *Config) { c.Keys = nil },
		ErrAuthorizerRequired: func(c *Config) { c.Authorizer = nil },
		ErrRegionRequired:     func(c *Config) { c.Region = "" },
		ErrBucketsRequired:    func(c *Config) { c.Buckets = nil },
	} {
		cfg := full
		clear(&cfg)
		if h, err := NewHandler(cfg); !errors.Is(err, want) || h != nil {
			t.Errorf("NewHandler = %v, %v, want %v", h, err, want)
		}
	}
}

func TestErrorXML(t *testing.T) {
	h, err := NewHandler(Config{
		Keys:       newKeys(t),
		Authorizer: adapters.NewNoOpAuthorizer(),
		Region:     testRegion,
		Buckets: func(context.Context, *adapters.Principal) (common.BucketManager, error) {
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	const detail = "backend detail"
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{common.ErrKeyNotFound, 404, "NoSuchKey"},
		{common.ErrMetadataNotFound, 404, "NoSuchKey"},
		{common.ErrBucketNotFound, 404, "NoSuchBucket"},
		{common.ErrBucketAlreadyExists, 409, "BucketAlreadyOwnedByYou"},
		{common.ErrBucketNotEmpty, 409, "BucketNotEmpty"},
		{common.ErrInvalidBucketName, 400, "InvalidBucketName"},
		{common.ErrUploadNotFound, 404, "NoSuchUpload"},
		{common.ErrPartTooSmall, 400, "EntityTooSmall"},
		{common.ErrInvalidPartOrder, 400, "InvalidPartOrder"},
		{common.ErrPartMismatch, 400, "InvalidPart"},
		{common.ErrInvalidPartNumber, 400, "InvalidArgument"},
		{common.ErrInvalidArgument, 400, "InvalidArgument"},
		{common.ErrAlreadyExists, 412, "PreconditionFailed"},
		{common.ErrNotSupported, 501, "NotImplemented"},
		{common.ErrBucketRootNotSet, 500, "InternalError"},
		{common.ErrProjectNotSet, 500, "InternalError"},
		{common.ErrPermissionDenied, 500, "InternalError"},
		{io.ErrUnexpectedEOF, 500, "InternalError"},

		{sigv4.ErrMisconfigured, 500, "InternalError"},
		{sigv4.ErrMissingAuthentication, 403, "AccessDenied"},
		{sigv4.ErrAmbiguousAuthentication, 400, "InvalidArgument"},
		{sigv4.ErrMalformedAuthentication, 400, "AuthorizationHeaderMalformed"},
		{sigv4.ErrInvalidScope, 400, "AuthorizationHeaderMalformed"},
		{sigv4.ErrNotImplemented, 501, "NotImplemented"},
		{sigv4.ErrSessionToken, 400, "InvalidToken"},
		{sigv4.ErrRequestTimeTooSkewed, 403, "RequestTimeTooSkewed"},
		{sigv4.ErrRequestExpired, 403, "AccessDenied"},
		{sigv4.ErrUnsignedHeader, 403, "AccessDenied"},
		{sigv4.ErrUnknownAccessKey, 403, "InvalidAccessKeyId"},
		{sigv4.ErrSignatureMismatch, 403, "SignatureDoesNotMatch"},
		{sigv4.ErrInvalidPayloadMode, 400, "InvalidRequest"},
		{sigv4.ErrInsecurePayload, 400, "InvalidRequest"},
		{sigv4.ErrPayloadMismatch, 400, "XAmzContentSHA256Mismatch"},
		{sigv4.ErrIncompleteBody, 400, "IncompleteBody"},
		{sigv4.ErrMissingDecodedLength, 411, "MissingContentLength"},
		{sigv4.ErrMalformedChunk, 400, "InvalidRequest"},
		{sigv4.ErrMalformedTrailer, 400, "MalformedTrailerError"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			ctx := context.WithValue(t.Context(), middleware.RequestIDContextKey, "req-1")
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/bucket/a%3Cb", nil)
			r.Header.Set("Authorization", "AWS4-HMAC-SHA256 x")
			w := httptest.NewRecorder()
			h.writeError(w, r, fmt.Errorf("%s: %w", detail, tc.err))

			var got errorBody
			if err := xml.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("body %q: %v", w.Body, err)
			}
			if w.Code != tc.status || got.Code != tc.code {
				t.Errorf("got %d %s, want %d %s", w.Code, got.Code, tc.status, tc.code)
			}
			if got.Resource != "/bucket/a<b" || got.RequestID != "req-1" || got.Message == "" {
				t.Errorf("error document = %+v", got)
			}
			if strings.Contains(w.Body.String(), detail) {
				t.Errorf("body %q carries the text of the backend", w.Body)
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/xml" {
				t.Errorf("Content-Type = %q", ct)
			}

			head := httptest.NewRecorder()
			r.Method = http.MethodHead
			h.writeError(head, r, tc.err)
			if head.Code != tc.status || head.Body.Len() != 0 {
				t.Errorf("HEAD = %d with %d bytes, want %d and no body", head.Code, head.Body.Len(), tc.status)
			}
		})
	}

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?X-Amz-Algorithm=x", nil)
	if got := toAPIError(r, sigv4.ErrInvalidScope); got != errMalformedQueryAuth {
		t.Errorf("a presigned request got %v", got)
	}
}

func TestAuthenticationErrors(t *testing.T) {
	keys := newKeys(t)
	srv := newServer(t, memoryManager(t), func(c *Config) { c.Keys = keys })
	srv.doAs(t, "NOBODY", http.MethodGet, "/", "").wantError(t, 403, "InvalidAccessKeyId")

	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	sign(t, r, aliceKey, "another-secret-of-enough-bytes", "")
	resp, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	response{status: resp.StatusCode, body: string(body)}.wantError(t, 403, "SignatureDoesNotMatch")

	keys.err = errors.New("directory is down")
	got := srv.do(t, http.MethodGet, "/", "")
	got.wantError(t, 500, "InternalError")
	if strings.Contains(got.body, "directory") {
		t.Errorf("body %q carries the text of the resolver", got.body)
	}
}
