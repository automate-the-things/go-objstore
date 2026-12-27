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
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// A second Configure that fails must leave the backend as the first one set
// it up: the old client never gets the new bucket, region or classes.
func TestS3_Configure_FailureKeepsOldState(t *testing.T) {
	destroyed := credHandle(t, "gone")
	if err := destroyed.Destroy(); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	good := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "secret")}

	tests := []struct {
		name     string
		override map[string]string
		creds    common.Credentials
		want     error
	}{
		{"unknown storage class", map[string]string{"storage_class": "NO_SUCH_CLASS"}, good, ErrUnknownStorageClass},
		{"empty bucket", map[string]string{"bucket": ""}, good, common.ErrBucketNotSet},
		{"missing secret handle", nil, common.Credentials{Key: good.Key}, common.ErrSecretKeyNotSet},
		{"destroyed handle", nil, common.Credentials{Key: good.Key, Secret: destroyed}, enclave.ErrEnclaveDestroyed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := New().(*S3)
			err := s.Configure(map[string]string{
				"bucket":                   "old-bucket",
				"region":                   "us-east-1",
				"multipartExpiry":          "48h",
				"storage_class":            "STANDARD_IA",
				"transition_storage_class": "GLACIER_IR",
			}, good)
			if err != nil {
				t.Fatalf("first Configure: %v", err)
			}
			client := s.svc
			if s.multipartExpiry != 48*time.Hour {
				t.Fatalf("multipartExpiry = %v after the first Configure, want 48h", s.multipartExpiry)
			}

			second := map[string]string{
				"bucket":                   "new-bucket",
				"region":                   "eu-west-1",
				"multipartExpiry":          "72h",
				"storage_class":            "ONEZONE_IA",
				"transition_storage_class": "DEEP_ARCHIVE",
			}
			maps.Copy(second, tt.override)
			if err := s.Configure(second, tt.creds); !errors.Is(err, tt.want) {
				t.Fatalf("second Configure: err = %v, want %v", err, tt.want)
			}

			if s.bucket != "old-bucket" {
				t.Errorf("bucket = %q, want old-bucket", s.bucket)
			}
			if s.region != "us-east-1" {
				t.Errorf("region = %q, want us-east-1", s.region)
			}
			if s.multipartExpiry != 48*time.Hour {
				t.Errorf("multipartExpiry = %v, want 48h", s.multipartExpiry)
			}
			if s.storageClass != "STANDARD_IA" {
				t.Errorf("storageClass = %q, want STANDARD_IA", s.storageClass)
			}
			if s.transitionClass != "GLACIER_IR" {
				t.Errorf("transitionClass = %q, want GLACIER_IR", s.transitionClass)
			}
			if s.svc != client {
				t.Error("the client was replaced by a failed Configure")
			}
		})
	}
}
