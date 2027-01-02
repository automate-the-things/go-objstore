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
	"testing"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
)

// TestS3_RemovePolicy_KeepsOtherRules: only the rule with the given ID goes. A
// rule without an ID, or one no policy can state, is written back as it was.
func TestS3_RemovePolicy_KeepsOtherRules(t *testing.T) {
	rule := func(id *string, prefix string) *s3.LifecycleRule {
		return &s3.LifecycleRule{
			ID:         id,
			Status:     aws.String("Enabled"),
			Filter:     &s3.LifecycleRuleFilter{Prefix: aws.String(prefix)},
			Expiration: &s3.LifecycleExpiration{Days: aws.Int64(30)},
		}
	}
	target := rule(aws.String("p"), "logs/")
	noID := rule(nil, "tmp/")
	disabled := rule(aws.String("off"), "old/")
	disabled.Status = aws.String("Disabled")
	uploads := &s3.LifecycleRule{
		Status:                         aws.String("Enabled"),
		Prefix:                         aws.String(""),
		AbortIncompleteMultipartUpload: &s3.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int64(7)},
	}

	tests := []struct {
		name        string
		rules, want []*s3.LifecycleRule
	}{
		{"mixed rules", []*s3.LifecycleRule{noID, target, disabled, uploads}, []*s3.LifecycleRule{noID, disabled, uploads}},
		{"only a rule without an ID is left", []*s3.LifecycleRule{target, noID}, []*s3.LifecycleRule{noID}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := asJSON(t, tt.want)
			svc := &mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{Rules: tt.rules}}
			if err := (&S3{bucket: "b", svc: svc}).RemovePolicy("p"); err != nil {
				t.Fatal(err)
			}
			if svc.lifecycleConfig == nil {
				t.Fatal("the lifecycle configuration was deleted")
			}
			if got := asJSON(t, svc.lifecycleConfig.Rules); got != want {
				t.Errorf("rules = %s, want %s", got, want)
			}
		})
	}
}

// TestS3_RemovePolicy_NoMatchWritesNothing: an ID that no rule has leaves the
// configuration alone.
func TestS3_RemovePolicy_NoMatchWritesNothing(t *testing.T) {
	refused := errors.New("unexpected write")
	svc := &mockS3Client{
		lifecycleConfig: &s3.BucketLifecycleConfiguration{Rules: []*s3.LifecycleRule{
			{Status: aws.String("Enabled"), Expiration: &s3.LifecycleExpiration{Days: aws.Int64(30)}},
		}},
		putBucketLifecycleConfigurationError: refused,
		deleteBucketLifecycleError:           refused,
	}
	if err := (&S3{bucket: "b", svc: svc}).RemovePolicy("p"); err != nil {
		t.Error(err)
	}
}
