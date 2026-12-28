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
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// checksumBackend configures a backend for endpoint; an empty endpoint is
// left out of the settings.
func checksumBackend(t *testing.T, endpoint string) *S3 {
	t.Helper()
	t.Setenv("AWS_REQUEST_CHECKSUM_CALCULATION", "")
	settings := map[string]string{"bucket": "test-bucket", "region": "us-east-1"}
	if endpoint != "" {
		settings["endpoint"] = endpoint
		settings["forcePathStyle"] = "true"
	}
	s := New().(*S3)
	creds := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")}
	if err := s.Configure(settings, creds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return s
}

// The upload of a part and the metadata update use one rule for the name of a
// directory bucket: the ending needs the ID of a zone before it.
func TestIsDirectoryBucket(t *testing.T) {
	for bucket, want := range map[string]bool{
		"base--use1-az4--x-s3":         true,
		"my-base--usw2-lax1-az1--x-s3": true,
		"point--use1-az4--xa-s3":       true,
		"base--x-s3":                   false,
		"point--xa-s3":                 false,
		"base--backup--x-s3":           false,
		"--use1-az4--x-s3":             false,
		"base--use1-az4--x-s3-logs":    false,
		"test-bucket":                  false,
		"":                             false,
	} {
		if got := isDirectoryBucket(bucket); got != want {
			t.Errorf("isDirectoryBucket(%q) = %v, want %v", bucket, got, want)
		}
	}
}

// AWS keeps the SDK default checksum; any other host gets one only where the
// API requires it.
func TestS3_RequestChecksum_ByEndpoint(t *testing.T) {
	const (
		supported = aws.RequestChecksumCalculationWhenSupported
		required  = aws.RequestChecksumCalculationWhenRequired
	)
	tests := []struct {
		name     string
		endpoint string
		want     aws.RequestChecksumCalculation
	}{
		{"no endpoint", "", supported},
		{"AWS", "https://s3.us-east-1.amazonaws.com", supported},
		{"AWS upper case with port", "https://S3.US-EAST-1.AMAZONAWS.COM:443", supported},
		{"AWS global", "https://s3.amazonaws.com", supported},
		{"AWS China", "https://s3.cn-north-1.amazonaws.com.cn", supported},
		{"AWS GovCloud FIPS", "https://s3-fips.us-gov-west-1.amazonaws.com", supported},
		{"AWS dual stack", "https://s3.dualstack.eu-west-1.amazonaws.com", supported},
		{"AWS region after a dash", "https://s3-us-west-2.amazonaws.com", supported},
		{"AWS accelerate", "https://s3-accelerate.dualstack.amazonaws.com", supported},
		{"AWS bucket host", "https://my.bucket.s3.us-east-1.amazonaws.com", supported},
		{"AWS access point", "https://name-123456789012.s3-accesspoint.us-east-1.amazonaws.com", supported},
		{"AWS interface endpoint", "https://bucket.vpce-1a2b3c4d-5e6f.s3.us-east-1.vpce.amazonaws.com", supported},
		{"AWS directory bucket", "https://name--use1-az4--x-s3.s3express-use1-az4.us-east-1.amazonaws.com", supported},
		{"AWS with a final dot", "https://s3.us-east-1.amazonaws.com./", supported},
		{"AWS with a final dot and port", "https://s3.us-east-1.amazonaws.com.:443", supported},
		{"AWS China with a final dot", "https://s3.cn-north-1.amazonaws.com.cn.", supported},
		{"AWS FIPS with a final dot", "https://s3-fips.us-gov-west-1.amazonaws.com.", supported},
		{"two final dots", "https://s3.us-east-1.amazonaws.com..", required},
		{"load balancer with a final dot", "https://s3-store-1234567890.us-east-1.elb.amazonaws.com.", required},
		{"bare AWS domain", "https://amazonaws.com", required},
		{"store behind an application load balancer", "https://s3-store-1234567890.us-east-1.elb.amazonaws.com", required},
		{"store behind a dual stack load balancer", "https://dualstack.s3-1234567890.us-east-1.elb.amazonaws.com", required},
		{"store behind a network load balancer", "https://s3-0123456789abcdef.elb.us-east-1.amazonaws.com", required},
		{"store behind a load balancer in China", "https://s3-1234567890.cn-north-1.elb.amazonaws.com.cn", required},
		{"store on EC2 in us-east-1", "http://ec2-203-0-113-25.compute-1.amazonaws.com:9000", required},
		{"store on EC2", "http://ec2-203-0-113-25.us-west-2.compute.amazonaws.com:9000", required},
		{"store behind an endpoint service", "https://vpce-1a2b-3c4d.vpce-svc-5e6f.us-east-1.vpce.amazonaws.com", required},
		{"custom", "https://s3.example.org:9000", required},
		{"look-alike suffix", "https://amazonaws.com.example.org", required},
		{"look-alike prefix", "https://notamazonaws.com", required},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := checksumBackend(t, tt.endpoint)
			if got := s.svc.(*s3.Client).Options().RequestChecksumCalculation; got != tt.want {
				t.Errorf("RequestChecksumCalculation = %v, want %v", got, tt.want)
			}
		})
	}
}

// The endpoint that counts is the one the client uses, which the SDK
// configuration can name as well.
func TestS3_RequestChecksum_ByConfiguredEndpoint(t *testing.T) {
	const (
		supported = aws.RequestChecksumCalculationWhenSupported
		required  = aws.RequestChecksumCalculationWhenRequired
		custom    = "https://s3.example.org:9000"
		awsHost   = "https://s3.us-east-1.amazonaws.com"
	)
	tests := []struct {
		name     string
		env      map[string]string
		endpoint string
		want     aws.RequestChecksumCalculation
	}{
		{"custom for S3", map[string]string{"AWS_ENDPOINT_URL_S3": custom}, "", required},
		{"custom for every service", map[string]string{"AWS_ENDPOINT_URL": custom}, "", required},
		{"AWS for S3", map[string]string{"AWS_ENDPOINT_URL_S3": awsHost}, "", supported},
		{"custom that is ignored", map[string]string{"AWS_ENDPOINT_URL_S3": custom, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "true"}, "", supported},
		{"the setting comes first", map[string]string{"AWS_ENDPOINT_URL_S3": custom}, awsHost, supported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, name := range []string{"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS"} {
				t.Setenv(name, tt.env[name])
			}
			s := checksumBackend(t, tt.endpoint)
			if got := s.svc.(*s3.Client).Options().RequestChecksumCalculation; got != tt.want {
				t.Errorf("RequestChecksumCalculation = %v, want %v", got, tt.want)
			}
		})
	}
}

// The check of a response is the choice of the SDK configuration, on every
// endpoint.
func TestS3_ResponseChecksum_FollowsConfiguration(t *testing.T) {
	const (
		supported = aws.ResponseChecksumValidationWhenSupported
		required  = aws.ResponseChecksumValidationWhenRequired
	)
	for _, endpoint := range []string{"", "https://s3.example.org:9000"} {
		for env, want := range map[string]aws.ResponseChecksumValidation{"": supported, "when_supported": supported, "when_required": required} {
			t.Run(fmt.Sprintf("%q, %q", endpoint, env), func(t *testing.T) {
				t.Setenv("AWS_RESPONSE_CHECKSUM_VALIDATION", env)
				s := checksumBackend(t, endpoint)
				if got := s.svc.(*s3.Client).Options().ResponseChecksumValidation; got != want {
					t.Errorf("ResponseChecksumValidation = %v, want %v", got, want)
				}
			})
		}
	}
}

// recordingTransport answers every request with 200 and keeps its headers.
type recordingTransport struct {
	headers []http.Header
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.headers = append(r.headers, req.Header.Clone())
	if req.Body != nil {
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			return nil, err
		}
		if err := req.Body.Close(); err != nil {
			return nil, err
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

// The SDK sends its default CRC as a trailer and names it in X-Amz-Trailer;
// X-Amz-Sdk-Checksum-Algorithm is only there when the input names an
// algorithm, which Put does not.
func TestS3_Put_SendsChecksumOnAWS(t *testing.T) {
	const header = "X-Amz-Trailer"
	tests := []struct {
		name     string
		endpoint string
		want     string
	}{
		{"AWS", "", "x-amz-checksum-crc32"},
		{"custom endpoint", "https://s3.example.org:9000", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := checksumBackend(t, tt.endpoint)
			transport := &recordingTransport{}
			s.svc = s3.New(s.svc.(*s3.Client).Options(), func(o *s3.Options) {
				o.HTTPClient = &http.Client{Transport: transport}
				o.RetryMaxAttempts = 1
			})
			if err := s.Put("key", bytes.NewReader([]byte("payload"))); err != nil {
				t.Fatalf("Put: %v", err)
			}
			if len(transport.headers) != 1 {
				t.Fatalf("requests = %d, want 1", len(transport.headers))
			}
			if got := transport.headers[0].Get(header); got != tt.want {
				t.Errorf("%s = %q, want %q", header, got, tt.want)
			}
			for name := range transport.headers[0] {
				if tt.want == "" && strings.HasPrefix(name, "X-Amz-Checksum-") {
					t.Errorf("unexpected checksum header %s", name)
				}
			}
		})
	}
}

// A custom endpoint gets the CRC of a Put when the SDK configuration asks for
// checksums by name.
func TestS3_Put_ChecksumSettingOnCustomEndpoint(t *testing.T) {
	for setting, want := range map[string]string{"when_supported": "x-amz-checksum-crc32", "when_required": ""} {
		t.Run(setting, func(t *testing.T) {
			t.Setenv("AWS_REQUEST_CHECKSUM_CALCULATION", setting)
			s := New().(*S3)
			settings := map[string]string{"bucket": "test-bucket", "region": "us-east-1", "endpoint": "https://s3.example.org:9000"}
			creds := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")}
			if err := s.Configure(settings, creds); err != nil {
				t.Fatalf("Configure: %v", err)
			}
			transport := &recordingTransport{}
			s.svc = s3.New(s.svc.(*s3.Client).Options(), func(o *s3.Options) {
				o.HTTPClient = &http.Client{Transport: transport}
				o.RetryMaxAttempts = 1
			})
			if err := s.Put("key", bytes.NewReader([]byte("payload"))); err != nil {
				t.Fatalf("Put: %v", err)
			}
			if len(transport.headers) != 1 {
				t.Fatalf("requests = %d, want 1", len(transport.headers))
			}
			if got := transport.headers[0].Get("X-Amz-Trailer"); got != want {
				t.Errorf("X-Amz-Trailer = %q, want %q", got, want)
			}
		})
	}
}

// sentRequest is one request of a multipart upload.
type sentRequest struct {
	header http.Header
	body   []byte
}

// uploadTransport answers the requests of a multipart upload as S3 does, with
// the checksum of a part in the answer, and keeps them.
type uploadTransport struct {
	creates, parts, completes []sentRequest
}

func (u *uploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	sent := sentRequest{header: req.Header.Clone()}
	if req.Body != nil {
		var err error
		if sent.body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}
	header, body := http.Header{}, ""
	q := req.URL.Query()
	switch {
	case req.Method == http.MethodPost && q.Has("uploads"):
		u.creates = append(u.creates, sent)
		body = `<InitiateMultipartUploadResult><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>`
	case req.Method == http.MethodPut && q.Has("partNumber"):
		u.parts = append(u.parts, sent)
		header.Set("ETag", `"part-etag"`)
		if sum := sent.header.Get("X-Amz-Checksum-Crc32"); sum != "" {
			header.Set("X-Amz-Checksum-Crc32", sum)
		}
	case req.Method == http.MethodPost && q.Has("uploadId"):
		u.completes = append(u.completes, sent)
		body = `<CompleteMultipartUploadResult><ETag>"whole"</ETag></CompleteMultipartUploadResult>`
	case req.Method == http.MethodGet && q.Has("uploads"):
		body = `<ListMultipartUploadsResult></ListMultipartUploadsResult>`
	default:
		return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func crc32Base64(b []byte) string {
	return base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)))
}

var multipartEndpoints = []struct {
	name     string
	endpoint string
	sum      bool // parts carry a CRC32
}{
	{"AWS", "", true},
	{"custom endpoint", "https://s3.example.org:9000", false},
}

// uploadBackend is a backend for endpoint whose requests end in the returned
// transport.
func uploadBackend(t *testing.T, endpoint string) (*S3, *uploadTransport) {
	t.Helper()
	s := checksumBackend(t, endpoint)
	transport := &uploadTransport{}
	s.svc = s3.New(s.svc.(*s3.Client).Options(), func(o *s3.Options) {
		o.HTTPClient = &http.Client{Transport: transport}
		o.RetryMaxAttempts = 1
	})
	return s, transport
}

// checkCreate wants the create to name the checksum of the parts, and none
// where the parts have none.
func (u *uploadTransport) checkCreate(t *testing.T, sum bool) {
	t.Helper()
	if len(u.creates) != 1 {
		t.Fatalf("creates = %d, want 1", len(u.creates))
	}
	algorithm, kind := "", ""
	if sum {
		algorithm, kind = "CRC32", "FULL_OBJECT"
	}
	h := u.creates[0].header
	if got := h.Get("X-Amz-Checksum-Algorithm"); got != algorithm {
		t.Errorf("create: checksum algorithm = %q, want %q", got, algorithm)
	}
	if got := h.Get("X-Amz-Checksum-Type"); got != kind {
		t.Errorf("create: checksum type = %q, want %q", got, kind)
	}
}

// checkSignedPart wants the SHA-256 of the part in the signature and, with sum,
// its CRC32 in a header.
func checkSignedPart(t *testing.T, part sentRequest, want []byte, sum bool) {
	t.Helper()
	if !bytes.Equal(part.body, want) {
		t.Errorf("part body has %d bytes, want the %d of the part", len(part.body), len(want))
	}
	if got := part.header.Get("X-Amz-Content-Sha256"); got != sha256Hex(want) {
		t.Errorf("payload hash = %q, want the sha256 of the part", got)
	}
	crc := ""
	if sum {
		crc = crc32Base64(want)
		if auth := part.header.Get("Authorization"); !strings.Contains(auth, "x-amz-checksum-crc32") {
			t.Errorf("the checksum header is not signed: %q", auth)
		}
	}
	if got := part.header.Get("X-Amz-Checksum-Crc32"); got != crc {
		t.Errorf("CRC32 = %q, want %q", got, crc)
	}
	if got := part.header.Get("X-Amz-Trailer"); got != "" {
		t.Errorf("trailer = %q, want none", got)
	}
}

// A large Put follows the checksum policy of its endpoint in the create, in
// every part and in the completion.
func TestS3_PutMultipart_Checksum(t *testing.T) {
	for _, tt := range multipartEndpoints {
		t.Run(tt.name, func(t *testing.T) {
			s, sent := uploadBackend(t, tt.endpoint)
			s.multipartThreshold, s.partSize = 1, common.MinPartSize
			payload := patterned(common.MinPartSize + 10)
			if err := s.Put("key", bytes.NewReader(payload)); err != nil {
				t.Fatalf("Put: %v", err)
			}
			sent.checkCreate(t, tt.sum)
			if len(sent.parts) != 2 || len(sent.completes) != 1 {
				t.Fatalf("parts = %d, completes = %d, want 2 and 1", len(sent.parts), len(sent.completes))
			}
			complete := string(sent.completes[0].body)
			for i, want := range [][]byte{payload[:common.MinPartSize], payload[common.MinPartSize:]} {
				checkSignedPart(t, sent.parts[i], want, tt.sum)
				if got := strings.Contains(complete, "<ChecksumCRC32>"+crc32Base64(want)+"</ChecksumCRC32>"); got != tt.sum {
					t.Errorf("completion names the CRC32 of part %d: %v, want %v", i+1, got, tt.sum)
				}
			}
		})
	}
}

// The calls of an explicit upload follow the same policy. common.CompletedPart
// holds no checksum, so the completion names none.
func TestS3_ExplicitMultipart_Checksum(t *testing.T) {
	for _, tt := range multipartEndpoints {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s, sent := uploadBackend(t, tt.endpoint)
			id, err := s.InitiateMultipartUpload(ctx, "key", nil)
			if err != nil {
				t.Fatalf("InitiateMultipartUpload: %v", err)
			}
			payloads := [][]byte{[]byte("a seekable part"), {}}
			parts := make([]common.CompletedPart, 0, len(payloads))
			for i, p := range payloads {
				info, err := s.UploadPart(ctx, "key", id, i+1, bytes.NewReader(p), int64(len(p)))
				if err != nil {
					t.Fatalf("UploadPart %d: %v", i+1, err)
				}
				parts = append(parts, common.CompletedPart{PartNumber: info.PartNumber, ETag: info.ETag})
			}
			if err := s.CompleteMultipartUpload(ctx, "key", id, parts); err != nil {
				t.Fatalf("CompleteMultipartUpload: %v", err)
			}
			// A completion may leave parts out, which S3 refuses for an
			// upload with a checksum algorithm.
			sent.checkCreate(t, false)
			if len(sent.parts) != len(payloads) || len(sent.completes) != 1 {
				t.Fatalf("parts = %d, completes = %d", len(sent.parts), len(sent.completes))
			}
			for i, p := range payloads {
				checkSignedPart(t, sent.parts[i], p, false)
				// A bucket on AWS with an Object Lock retention wants one of the
				// two. Another endpoint gets neither.
				want := ""
				if tt.sum {
					want = contentMD5(p)
				}
				if got := sent.parts[i].header.Get("Content-Md5"); got != want {
					t.Errorf("Content-MD5 = %q, want %q", got, want)
				}
			}
			if body := string(sent.completes[0].body); strings.Contains(body, "Checksum") {
				t.Errorf("completion = %s, want no checksum", body)
			}
		})
	}
}

// A part of an explicit upload that cannot be read twice goes without a checksum:
// its upload names no algorithm.
func TestS3_UploadPart_StreamedChecksum(t *testing.T) {
	for _, payload := range []string{"a streamed part", ""} {
		for _, tt := range multipartEndpoints {
			t.Run(fmt.Sprintf("%s, %d bytes", tt.name, len(payload)), func(t *testing.T) {
				s, sent := uploadBackend(t, tt.endpoint)
				_, err := s.UploadPart(context.Background(), "key", "upload-1", 1, onlyReader{strings.NewReader(payload)}, int64(len(payload)))
				if err != nil {
					t.Fatalf("UploadPart: %v", err)
				}
				if len(sent.parts) != 1 {
					t.Fatalf("parts = %d, want 1", len(sent.parts))
				}
				part := sent.parts[0]
				if got := part.header.Get("X-Amz-Content-Sha256"); got != "UNSIGNED-PAYLOAD" || string(part.body) != payload {
					t.Errorf("payload hash = %q, body = %q, want the plain part", got, part.body)
				}
				if got := part.header.Get("X-Amz-Trailer") + part.header.Get("X-Amz-Checksum-Crc32"); got != "" {
					t.Errorf("checksum = %q, want none", got)
				}
			})
		}
	}
}
