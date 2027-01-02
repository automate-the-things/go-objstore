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
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/lifecycletest"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
)

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestS3_AddPolicy_KeepsProviderOnlyRule: a listed rule that a policy does not
// state in full stays as it is when a client sends the policy back.
func TestS3_AddPolicy_KeepsProviderOnlyRule(t *testing.T) {
	logs := &s3.LifecycleRuleFilter{Prefix: aws.String("logs/")}
	days := &s3.LifecycleExpiration{Days: aws.Int64(365)}
	move := func(class string) []*s3.Transition {
		return []*s3.Transition{{Days: aws.Int64(30), StorageClass: aws.String(class)}}
	}
	tests := []struct {
		name         string
		rule         s3.LifecycleRule
		providerOnly bool
	}{
		{"delete", s3.LifecycleRule{Filter: logs, Expiration: days}, false},
		{"archive", s3.LifecycleRule{Filter: logs, Transitions: move("GLACIER")}, false},
		{"tag", s3.LifecycleRule{Expiration: days, Filter: &s3.LifecycleRuleFilter{
			Tag: &s3.Tag{Key: aws.String("tier"), Value: aws.String("tmp")}}}, true},
		{"archive then delete", s3.LifecycleRule{Filter: logs, Expiration: days, Transitions: move("GLACIER")}, true},
		{"another storage class", s3.LifecycleRule{Filter: logs, Transitions: move("STANDARD_IA")}, true},
		{"two transitions", s3.LifecycleRule{Filter: logs, Transitions: append(move("GLACIER"), move("DEEP_ARCHIVE")...)}, true},
		{"old versions", s3.LifecycleRule{Filter: logs, Expiration: days,
			NoncurrentVersionExpiration: &s3.NoncurrentVersionExpiration{NoncurrentDays: aws.Int64(7)}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := tt.rule
			rule.ID, rule.Status = aws.String("r"), aws.String("Enabled")
			svc := &mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{Rules: []*s3.LifecycleRule{&rule}}}
			store := &S3{bucket: "b", svc: svc}
			before := asJSON(t, svc.lifecycleConfig.Rules)
			policies, providerOnly, err := store.lifecycleRules()
			if err != nil {
				t.Fatal(err)
			}
			if len(policies) != 1 || slices.Contains(providerOnly, "r") != tt.providerOnly {
				t.Fatalf("policies = %+v, provider only %q, want one policy, provider only: %v", policies, providerOnly, tt.providerOnly)
			}
			err = store.AddPolicy(policies[0])
			if !tt.providerOnly {
				if err != nil {
					t.Fatalf("AddPolicy error = %v, want the rule replaced", err)
				}
				if n := len(svc.lifecycleConfig.Rules); n != 1 {
					t.Errorf("%d rules after the replacement, want 1", n)
				}
				return
			}
			if !errors.Is(err, common.ErrProviderOnlyPolicy) {
				t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
			}
			if after := asJSON(t, svc.lifecycleConfig.Rules); after != before {
				t.Errorf("rules = %s, want them unchanged: %s", after, before)
			}
		})
	}
}

// TestS3_AddPolicy_KeepsUnlistedRule: a rule that GetPolicies leaves out is
// not replaced by a policy with its ID.
func TestS3_AddPolicy_KeepsUnlistedRule(t *testing.T) {
	svc := &mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{Rules: []*s3.LifecycleRule{{
		ID: aws.String("r"), Status: aws.String("Disabled"), Prefix: aws.String("logs/"),
		Expiration: &s3.LifecycleExpiration{Days: aws.Int64(7)},
	}}}}
	before := asJSON(t, svc.lifecycleConfig.Rules)
	err := (&S3{bucket: "b", svc: svc}).AddPolicy(common.LifecyclePolicy{ID: "r", Retention: 24 * time.Hour, Action: "delete"})
	if !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
	}
	if after := asJSON(t, svc.lifecycleConfig.Rules); after != before {
		t.Errorf("rules = %s, want them unchanged: %s", after, before)
	}
}

// TestS3_AddPolicy_RefusesMarkedPolicy: a policy that another store marked as
// not stating its rule in full does not become a rule for the whole prefix.
func TestS3_AddPolicy_RefusesMarkedPolicy(t *testing.T) {
	svc := &mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{}}
	marked := common.LifecyclePolicy{ID: "tagged", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete"}
	providerrule.Mark(&marked)
	if err := (&S3{bucket: "b", svc: svc}).AddPolicy(marked); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
	}
	if rules := svc.lifecycleConfig.Rules; len(rules) != 0 {
		t.Errorf("rules = %s, want none", asJSON(t, rules))
	}
}

// TestS3_LifecycleRules_NamesUnlistedRules: an enabled rule that no policy can
// stand for is named as one only S3 can apply, and a disabled one is not.
func TestS3_LifecycleRules_NamesUnlistedRules(t *testing.T) {
	old := &s3.NoncurrentVersionExpiration{NoncurrentDays: aws.Int64(7)}
	store := &S3{bucket: "b", svc: &mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{Rules: []*s3.LifecycleRule{
		{ID: aws.String("old"), Status: aws.String("Enabled"), Prefix: aws.String(""), NoncurrentVersionExpiration: old},
		{Status: aws.String("Enabled"), Prefix: aws.String(""), NoncurrentVersionExpiration: old},
		{ID: aws.String("off"), Status: aws.String("Disabled"), Prefix: aws.String(""), NoncurrentVersionExpiration: old},
	}}}}
	policies, providerOnly, err := store.lifecycleRules()
	if want := []string{"old", ruleWithoutID}; err != nil || len(policies) != 0 || !slices.Equal(providerOnly, want) {
		t.Errorf("lifecycleRules = %+v, %q, %v, want no policy and %q", policies, providerOnly, err, want)
	}
}

// TestS3_PassLeavesProviderRule: a pass does not apply a rule with a tag by its
// prefix alone, also not through a type that embeds or hides the store.
func TestS3_PassLeavesProviderRule(t *testing.T) {
	days := &s3.LifecycleExpiration{Days: aws.Int64(30)}
	store := &S3{bucket: "b", svc: &mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{Rules: []*s3.LifecycleRule{
		{ID: aws.String("tagged"), Status: aws.String("Enabled"), Expiration: days, Filter: &s3.LifecycleRuleFilter{
			Tag: &s3.Tag{Key: aws.String("tier"), Value: aws.String("tmp")}}},
		{ID: aws.String("plain"), Status: aws.String("Enabled"), Expiration: days, Filter: &s3.LifecycleRuleFilter{Prefix: aws.String("logs/")}},
	}}}}
	lifecycletest.LeavesProviderRule(t, "tagged", map[string]common.Storage{
		"store": store, "embedded": struct{ *S3 }{store},
	})
}
