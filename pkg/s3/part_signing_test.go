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
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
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

// AWS_REQUEST_CHECKSUM_CALCULATION is about the CRC: a part of an explicit upload
// has its Content-MD5 with every value, and never a CRC.
func TestS3_UploadPart_ContentMD5WithChecksumSetting(t *testing.T) {
	payload := []byte("a seekable part")
	want := ""
	if !fips140.Enabled() {
		sum := md5.Sum(payload)
		want = base64.StdEncoding.EncodeToString(sum[:])
	}
	for _, setting := range []string{"", "when_supported", "when_required"} {
		for _, tt := range multipartEndpoints {
			t.Run(tt.name+" "+setting, func(t *testing.T) {
				// checksumBackend clears the variable, so the client is built here.
				t.Setenv("AWS_REQUEST_CHECKSUM_CALCULATION", setting)
				settings := map[string]string{"bucket": "test-bucket", "region": "us-east-1", "endpoint": tt.endpoint}
				creds := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")}
				s := New().(*S3)
				if err := s.Configure(settings, creds); err != nil {
					t.Fatalf("Configure: %v", err)
				}
				if got := sendsChecksum(s.svc.(*s3.Client).Options()); got != (tt.sum && setting != "when_required") {
					t.Fatalf("the client sends a CRC: %v", got)
				}
				sent := &uploadTransport{}
				s.svc = s3.New(s.svc.(*s3.Client).Options(), func(o *s3.Options) {
					o.HTTPClient = &http.Client{Transport: sent}
				})
				if _, err := s.UploadPart(context.Background(), "key", "upload-1", 1, bytes.NewReader(payload), int64(len(payload))); err != nil {
					t.Fatalf("UploadPart: %v", err)
				}
				if len(sent.parts) != 1 {
					t.Fatalf("parts = %d, want 1", len(sent.parts))
				}
				part := sent.parts[0]
				checkSignedPart(t, part, payload, false)
				if got := part.header.Get("Content-Md5"); got != want {
					t.Errorf("Content-MD5 = %q, want %q", got, want)
				}
				if auth := part.header.Get("Authorization"); want != "" && !strings.Contains(auth, "content-md5") {
					t.Errorf("the Content-MD5 is not signed: %q", auth)
				}
			})
		}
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
