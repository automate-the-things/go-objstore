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
	creds := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "secret")}
	if err := s.Configure(settings, creds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return s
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
		{"AWS bare domain", "https://amazonaws.com", supported},
		{"AWS China", "https://s3.cn-north-1.amazonaws.com.cn", supported},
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
