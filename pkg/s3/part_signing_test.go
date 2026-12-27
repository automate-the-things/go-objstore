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
	"crypto/fips140"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	servererrors "github.com/jeremyhahn/go-objstore/pkg/server/errors"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// firstReadCanceler cancels a context in its first read and counts the reads.
type firstReadCanceler struct {
	*bytes.Reader
	cancel context.CancelFunc
	reads  int
}

func (r *firstReadCanceler) Read(p []byte) (int, error) {
	r.reads++
	r.cancel()
	return r.Reader.Read(p)
}

// abortTransport is an uploadTransport that also takes the abort of an upload.
type abortTransport struct {
	uploadTransport
	aborts int
}

func (a *abortTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodDelete && req.URL.Query().Has("uploadId") {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		a.aborts++
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	}
	return a.uploadTransport.RoundTrip(req)
}

// The hash of a part stops when the caller gives up, and an automatic upload is
// aborted. The caller of an explicit upload aborts it.
func TestS3_PartHash_StopsOnCancel(t *testing.T) {
	const size = common.MinPartSize
	tests := []struct {
		name   string
		send   func(ctx context.Context, s *S3, r *firstReadCanceler) error
		aborts int
	}{
		{"Put", func(ctx context.Context, s *S3, r *firstReadCanceler) error {
			return s.PutWithContext(ctx, "key", r)
		}, 1},
		{"UploadPart", func(ctx context.Context, s *S3, r *firstReadCanceler) error {
			_, err := s.UploadPart(ctx, "key", "upload-1", 1, r, size)
			return err
		}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := uploadBackend(t, "")
			s.multipartThreshold, s.partSize = 1, size
			sent := &abortTransport{}
			s.svc = s3.New(s.svc.(*s3.Client).Options(), func(o *s3.Options) {
				o.HTTPClient = &http.Client{Transport: sent}
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := &firstReadCanceler{Reader: bytes.NewReader(patterned(size)), cancel: cancel}
			if err := tt.send(ctx, s, r); !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
			if r.reads != 1 {
				t.Errorf("reads = %d, want none after the cancel", r.reads)
			}
			if len(sent.parts) != 0 || len(sent.completes) != 0 {
				t.Errorf("parts = %d, completes = %d, want none", len(sent.parts), len(sent.completes))
			}
			if sent.aborts != tt.aborts {
				t.Errorf("aborts = %d, want %d", sent.aborts, tt.aborts)
			}
		})
	}
}

// contentMD5 is the Content-MD5 of a signed part. FIPS 140 mode has no MD5.
func contentMD5(payload []byte) string {
	if fips140.Enabled() {
		return ""
	}
	sum := md5.Sum(payload)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// sharedChecksumSetting writes an SDK configuration file that sets the checksum
// calculation to value, and makes the SDK read it.
func sharedChecksumSetting(t *testing.T, value string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte("[default]\nrequest_checksum_calculation = "+value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", path)
}

// A seekable part of an explicit upload never has a CRC. On AWS it has a
// Content-MD5 with every checksum setting, on another endpoint only when the
// setting asks for checksums, and in a directory bucket never.
func TestS3_UploadPart_ContentMD5(t *testing.T) {
	const (
		custom    = "https://s3.example.org:9000"
		supported = "when_supported"
		required  = "when_required"
		directory = "name--use1-az4--x-s3"
	)
	payload := []byte("a seekable part")
	tests := []struct {
		name                         string
		bucket, endpoint, env, share string
		policy, md5                  bool // the client sends checksums; the part has a Content-MD5
	}{
		{name: "AWS", policy: true, md5: true},
		{name: "AWS when_supported", env: supported, policy: true, md5: true},
		{name: "AWS when_required", env: required, md5: true},
		{name: "custom", endpoint: custom},
		{name: "custom when_required", endpoint: custom, env: required},
		{name: "custom when_supported", endpoint: custom, env: supported, policy: true, md5: true},
		{name: "custom when_supported in the file", endpoint: custom, share: supported, policy: true, md5: true},
		{name: "custom, the environment comes before the file", endpoint: custom, env: required, share: supported},
		{name: "directory bucket", bucket: directory, policy: true},
		{name: "directory bucket when_required", bucket: directory, env: required},
		{name: "directory bucket access point", bucket: "point--use1-az4--xa-s3", policy: true},
		{name: "directory bucket name on a custom endpoint", bucket: directory, endpoint: custom, env: supported, policy: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// checksumBackend clears the variable, so the client is built here.
			t.Setenv("AWS_REQUEST_CHECKSUM_CALCULATION", tt.env)
			if tt.share != "" {
				sharedChecksumSetting(t, tt.share)
			}
			bucket := tt.bucket
			if bucket == "" {
				bucket = "test-bucket"
			}
			settings := map[string]string{"bucket": bucket, "region": "us-east-1", "endpoint": tt.endpoint}
			creds := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")}
			s := New().(*S3)
			if err := s.Configure(settings, creds); err != nil {
				t.Fatalf("Configure: %v", err)
			}
			if got := sendsChecksum(s.svc.(*s3.Client).Options()); got != tt.policy {
				t.Errorf("the client sends checksums: %v, want %v", got, tt.policy)
			}
			sent := &uploadTransport{}
			s.svc = s3.New(s.svc.(*s3.Client).Options(), func(o *s3.Options) {
				o.HTTPClient = &http.Client{Transport: sent}
				o.RetryMaxAttempts = 1
				// The session of a directory bucket is a request of its own.
				o.DisableS3ExpressSessionAuth = aws.Bool(true)
			})
			if _, err := s.UploadPart(context.Background(), "key", "upload-1", 1, bytes.NewReader(payload), int64(len(payload))); err != nil {
				t.Fatalf("UploadPart: %v", err)
			}
			if len(sent.parts) != 1 {
				t.Fatalf("parts = %d, want 1", len(sent.parts))
			}
			part := sent.parts[0]
			checkSignedPart(t, part, payload, false)
			want := ""
			if tt.md5 {
				want = contentMD5(payload)
			}
			if got := part.header.Get("Content-Md5"); got != want {
				t.Errorf("Content-MD5 = %q, want %q", got, want)
			}
			if auth := part.header.Get("Authorization"); want != "" && !strings.Contains(auth, "content-md5") {
				t.Errorf("the Content-MD5 is not signed: %q", auth)
			}
		})
	}
}

// refusedListFake refuses the annotation query with err from its call number from
// on.
type refusedListFake struct {
	*taggedFake
	err         error
	from, calls int
}

func (f *refusedListFake) ListObjectAnnotations(ctx context.Context, in *s3.ListObjectAnnotationsInput, optFns ...func(*s3.Options)) (*s3.ListObjectAnnotationsOutput, error) {
	f.calls++
	if f.calls >= f.from {
		return nil, f.err
	}
	return f.taggedFake.ListObjectAnnotations(ctx, in, optFns...)
}

// MethodNotAllowed can come from a gateway in front of a store that has
// annotations, so the object is not replaced.
func TestS3_UpdateMetadata_AnnotationsMethodNotAllowed(t *testing.T) {
	update := func(from int) (*refusedListFake, error) {
		f := &refusedListFake{taggedFake: newTaggedFake(), err: awsErr(codeMethodNotAllowed), from: from}
		s := &S3{svc: f, bucket: "test-bucket"}
		return f, s.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
	}
	check := func(t *testing.T, f *refusedListFake, err error) {
		t.Helper()
		if !errors.Is(err, common.ErrNotSupported) || !errors.Is(err, f.err) {
			t.Errorf("err = %v, want ErrNotSupported and %v", err, f.err)
		}
	}
	t.Run("first check", func(t *testing.T) {
		f, err := update(1)
		check(t, f, err)
		f.startedNothing(t)
	})
	t.Run("recheck", func(t *testing.T) {
		f, err := update(2)
		check(t, f, err)
		if f.create == nil || f.complete != nil {
			t.Errorf("created %v, completed %v, want an upload that is not completed", f.create != nil, f.complete != nil)
		}
		if len(f.aborts) != 1 || aws.ToString(f.aborts[0].Key) != "key" {
			t.Errorf("aborts = %+v, want one", f.aborts)
		}
	})
}

// A remote client learns of a conflict as a failed precondition, also when the
// other writer left grants that an update does not support.
func TestS3_UpdateMetadata_ConflictForRemoteClients(t *testing.T) {
	refused := &selfCopyFake{etag: aws.String(`"read"`), completeErr: awsErr(codePreconditionFailed)}
	shared := &grantedFake{lockedFake: newLockedFake(maxCopyObjectSize + 1), acl: aclOf()}
	shared.afterRead = func(*lockedFake) { shared.acl = aclOf(grantTo("reader", types.PermissionRead)) }
	for _, tt := range []struct {
		name   string
		update func() error
	}{
		{"replaced object", refused.update},
		{"new grant", shared.update},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.update()
			if !errors.Is(err, ErrObjectChanged) {
				t.Fatalf("err = %v, want ErrObjectChanged", err)
			}
			if got := common.Classify(err); got != common.CodeFailedPrecondition {
				t.Errorf("Classify = %v, want %v", got, common.CodeFailedPrecondition)
			}
			if got, _ := servererrors.HTTPStatus(err); got != http.StatusPreconditionFailed {
				t.Errorf("HTTPStatus = %d, want %d", got, http.StatusPreconditionFailed)
			}
			if got := status.Code(servererrors.GRPCStatus(err)); got != codes.FailedPrecondition {
				t.Errorf("GRPCStatus = %v, want %v", got, codes.FailedPrecondition)
			}
			if got, _ := servererrors.JSONRPCError(err); got != jsonrpc.CodePreconditionFailed {
				t.Errorf("JSONRPCError = %d, want %d", got, jsonrpc.CodePreconditionFailed)
			}
		})
	}
}
