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
	"context"
	"errors"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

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

// TestS3_Configure_FailureKeepsState checks that a Configure that fails leaves
// the client, the bucket and the conditional put setting of the one before it.
func TestS3_Configure_FailureKeepsState(t *testing.T) {
	good := common.Credentials{Key: credHandle(t, "ak"), Secret: credHandle(t, "sk")}
	for name, tc := range map[string]struct {
		settings map[string]string
		creds    common.Credentials
	}{
		"NoBucket":     {map[string]string{"region": "eu-west-1"}, good},
		"NoAccessKey":  {map[string]string{"bucket": "other", "region": "eu-west-1"}, common.Credentials{Secret: credHandle(t, "sk")}},
		"NoSecretKey":  {map[string]string{"bucket": "other", "region": "eu-west-1"}, common.Credentials{Key: credHandle(t, "ak")}},
		"WrongSetting": {map[string]string{"bucket": "other", ConditionalPutSetting: "yes"}, good},
	} {
		t.Run(name, func(t *testing.T) {
			s := &S3{}
			err := s.Configure(map[string]string{"bucket": "b", "region": "us-east-1", "endpoint": "http://localhost:9000"}, good)
			if err != nil {
				t.Fatalf("Configure: %v", err)
			}
			client := s.svc
			if err := s.Configure(tc.settings, tc.creds); err == nil {
				t.Fatal("the second Configure succeeded")
			}
			if s.svc != client || s.bucket != "b" || s.region != "us-east-1" {
				t.Errorf("state after the failure: same client %v, bucket %q, region %q", s.svc == client, s.bucket, s.region)
			}
			err = s.PutIfAbsent(context.Background(), "key", conditionaltest.UnreadReader(t), nil)
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("PutIfAbsent = %v, want %v", err, common.ErrNotSupported)
			}
		})
	}
}
