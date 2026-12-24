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
	"math"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
)

// TestS3_GetPolicies_ConditionsStayWithProvider: every rule with an age is
// returned, but only one whose conditions a policy states in full may be
// applied by a manual pass.
func TestS3_GetPolicies_ConditionsStayWithProvider(t *testing.T) {
	tag := &s3.Tag{Key: aws.String("tier"), Value: aws.String("tmp")}
	days := &s3.LifecycleExpiration{Days: aws.Int64(7)}
	tests := []struct {
		name        string
		rule        s3.LifecycleRule
		listed      bool
		enforceable bool
		prefix      string
	}{
		{"filter prefix", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{Prefix: aws.String("logs/")}}, true, true, "logs/"},
		{"whole bucket", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{Prefix: aws.String("")}}, true, true, ""},
		{"rule-level prefix", s3.LifecycleRule{Expiration: days, Prefix: aws.String("old/")}, true, true, "old/"},
		{"and with a prefix only", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{And: &s3.LifecycleRuleAndOperator{Prefix: aws.String("and/")}}}, true, true, "and/"},
		{"tag", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{Tag: tag}}, true, false, ""},
		{"larger than", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{ObjectSizeGreaterThan: aws.Int64(1)}}, true, false, ""},
		{"smaller than", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{ObjectSizeLessThan: aws.Int64(1)}}, true, false, ""},
		{"and with prefix and tag", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{And: &s3.LifecycleRuleAndOperator{Prefix: aws.String("and/"), Tags: []*s3.Tag{tag}}}}, true, false, "and/"},
		{"and with prefix and size", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{And: &s3.LifecycleRuleAndOperator{Prefix: aws.String("and/"), ObjectSizeLessThan: aws.Int64(1)}}}, true, false, "and/"},
		{"and without a prefix", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{And: &s3.LifecycleRuleAndOperator{Tags: []*s3.Tag{tag}}}}, true, false, ""},
		{"filter with nothing the SDK knows", s3.LifecycleRule{Expiration: days,
			Filter: &s3.LifecycleRuleFilter{}}, true, false, ""},
		{"no filter and no prefix", s3.LifecycleRule{Expiration: days}, true, false, ""},
		{"rule-level prefix beside a filter", s3.LifecycleRule{Expiration: days, Prefix: aws.String("old/"),
			Filter: &s3.LifecycleRuleFilter{Tag: tag}}, true, false, "old/"},
		{"days beside a date", s3.LifecycleRule{Prefix: aws.String("old/"),
			Expiration: &s3.LifecycleExpiration{Days: aws.Int64(7), Date: aws.Time(time.Now())}}, true, false, "old/"},
		{"more days than a duration holds", s3.LifecycleRule{Prefix: aws.String("old/"),
			Expiration: &s3.LifecycleExpiration{Days: aws.Int64(math.MaxInt32)}}, true, false, "old/"},
		{"date", s3.LifecycleRule{Prefix: aws.String("old/"),
			Expiration: &s3.LifecycleExpiration{Date: aws.Time(time.Now())}}, false, false, ""},
		{"expired delete marker", s3.LifecycleRule{Prefix: aws.String("old/"),
			Expiration: &s3.LifecycleExpiration{ExpiredObjectDeleteMarker: aws.Bool(true)}}, false, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := tt.rule
			rule.ID = aws.String("r")
			rule.Status = aws.String("Enabled")
			store := &S3{bucket: "b", svc: &mockS3Client{
				lifecycleConfig: &s3.BucketLifecycleConfiguration{Rules: []*s3.LifecycleRule{&rule}},
			}}
			policies, err := store.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if got := len(policies) == 1; got != tt.listed {
				t.Fatalf("policies = %+v, want listed = %v", policies, tt.listed)
			}
			if tt.listed && policies[0].Prefix != tt.prefix {
				t.Errorf("prefix = %q, want %q", policies[0].Prefix, tt.prefix)
			}
			if got := len(common.EnforceablePolicies(context.Background(), policies)) == 1; got != tt.enforceable {
				t.Errorf("enforceable = %v, want %v: %+v", got, tt.enforceable, policies)
			}
		})
	}
}

// TestS3_AddPolicy_RefusesProviderOnly: a policy that does not state its
// rule in full is not written back, where it would match more objects.
func TestS3_AddPolicy_RefusesProviderOnly(t *testing.T) {
	store := &S3{bucket: "b", svc: &mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{}}}
	err := store.AddPolicy(common.LifecyclePolicy{ID: "r", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete", ProviderOnly: true})
	if !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
	}
}
