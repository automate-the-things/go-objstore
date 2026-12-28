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
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// addressTransport answers every request with 200 and keeps its host and path.
type addressTransport struct {
	addresses []string
}

func (a *addressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	a.addresses = append(a.addresses, req.URL.Host+req.URL.Path)
	// The SDK has the checksum trailer only after the body is read.
	if req.Body != nil {
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			return nil, err
		}
		if err := req.Body.Close(); err != nil {
			return nil, err
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
}

// forcePathStyle counts for the endpoint in use, which the SDK configuration can
// name as well.
func TestS3_ForcePathStyle_ByEndpoint(t *testing.T) {
	const (
		fromEnv     = "https://env.example.org:9000"
		fromSetting = "https://set.example.org:9000"
	)
	tests := []struct {
		name      string
		env       map[string]string
		endpoint  string
		pathStyle string
		want      string
	}{
		{"S3 endpoint of the environment", map[string]string{"AWS_ENDPOINT_URL_S3": fromEnv}, "", "true", "env.example.org:9000/bucket-one/key"},
		{"endpoint of the environment", map[string]string{"AWS_ENDPOINT_URL": fromEnv}, "", "true", "env.example.org:9000/bucket-one/key"},
		{"environment, false", map[string]string{"AWS_ENDPOINT_URL_S3": fromEnv}, "", "false", "bucket-one.env.example.org:9000/key"},
		{"environment, not given", map[string]string{"AWS_ENDPOINT_URL_S3": fromEnv}, "", "", "bucket-one.env.example.org:9000/key"},
		{"the setting comes first", map[string]string{"AWS_ENDPOINT_URL_S3": fromEnv}, fromSetting, "true", "set.example.org:9000/bucket-one/key"},
		{"setting, not given", nil, fromSetting, "", "bucket-one.set.example.org:9000/key"},
		{"no endpoint", nil, "", "true", "bucket-one.s3.us-east-1.amazonaws.com/key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, name := range []string{"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS"} {
				t.Setenv(name, tt.env[name])
			}
			settings := map[string]string{"bucket": "bucket-one", "region": "us-east-1", "endpoint": tt.endpoint}
			if tt.pathStyle != "" {
				settings["forcePathStyle"] = tt.pathStyle
			}
			s := &S3{}
			// FIPS 140 mode refuses to sign with a short secret.
			creds := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")}
			if err := s.Configure(settings, creds); err != nil {
				t.Fatalf("Configure: %v", err)
			}
			sent := &addressTransport{}
			s.svc = s3.New(s.svc.(*s3.Client).Options(), func(o *s3.Options) {
				o.HTTPClient = &http.Client{Transport: sent}
				o.RetryMaxAttempts = 1
			})
			if err := s.Put("key", bytes.NewReader([]byte("payload"))); err != nil {
				t.Fatalf("Put: %v", err)
			}
			if len(sent.addresses) != 1 || sent.addresses[0] != tt.want {
				t.Errorf("requests to %q, want one to %q", sent.addresses, tt.want)
			}
		})
	}
}

func TestS3_Configure_Errors(t *testing.T) {
	s := &S3{}
	if err := s.Configure(map[string]string{}, noCreds); err == nil {
		t.Fatalf("expected error for missing bucket")
	}
}

func TestS3_Configure_WithEndpointAndCreds(t *testing.T) {
	s := &S3{}
	err := s.Configure(map[string]string{
		"bucket":         "b",
		"region":         "us-east-1",
		"endpoint":       "http://localhost:9000",
		"forcePathStyle": "true",
	}, common.Credentials{Key: credHandle(t, "ak"), Secret: credHandle(t, "sk")})
	if err != nil {
		t.Fatalf("unexpected configure error: %v", err)
	}
	if s.svc == nil {
		t.Fatalf("expected svc initialized")
	}
}
