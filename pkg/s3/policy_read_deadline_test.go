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
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/service/s3"
)

// slowAnswer is how long a stalled call takes, so that a reader that waits for
// it gets an answer and the test fails without a hang.
const slowAnswer = 2 * time.Second

// GetBucketLifecycleConfigurationWithContext gives the answer of the call
// without a context.
func (m *mockS3Client) GetBucketLifecycleConfigurationWithContext(_ context.Context, input *s3.GetBucketLifecycleConfigurationInput, _ ...request.Option) (*s3.GetBucketLifecycleConfigurationOutput, error) {
	return m.GetBucketLifecycleConfiguration(input)
}

// stalledS3Client answers a read of the rules slowly, or at the end of its
// context with the error of the SDK.
type stalledS3Client struct {
	mockS3Client
	calls   int
	limited bool // the context has a deadline
	ended   bool // the context ended during the call
}

func (c *stalledS3Client) GetBucketLifecycleConfigurationWithContext(ctx context.Context, input *s3.GetBucketLifecycleConfigurationInput, _ ...request.Option) (*s3.GetBucketLifecycleConfigurationOutput, error) {
	c.calls++
	_, c.limited = ctx.Deadline()
	select {
	case <-ctx.Done():
		c.ended = true
		return nil, awserr.New(request.CanceledErrorCode, "request context canceled", ctx.Err())
	case <-time.After(slowAnswer):
		return c.GetBucketLifecycleConfiguration(input)
	}
}

// TestS3_PolicyReadEndsWithTheCaller: a read ends with its context, in the call
// of S3 and in the wait for a policy change.
func TestS3_PolicyReadEndsWithTheCaller(t *testing.T) {
	for name, tc := range map[string]struct {
		locked bool
		calls  int
	}{
		"call of S3":    {calls: 1},
		"policy change": {locked: true},
	} {
		t.Run(name, func(t *testing.T) {
			client := &stalledS3Client{mockS3Client: mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{}}}
			store := &S3{bucket: "box", svc: client}
			if tc.locked {
				store.policiesMutex.Lock()
				time.AfterFunc(slowAnswer, store.policiesMutex.Unlock)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			if _, err := lifecycle.ReadRulesContext(ctx, store); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("ReadRulesContext error = %v, want %v", err, context.DeadlineExceeded)
			}
			if client.calls != tc.calls || client.ended != (tc.calls > 0) {
				t.Errorf("%d calls, ended with the context: %v, want %d and %v", client.calls, client.ended, tc.calls, tc.calls > 0)
			}
		})
	}
}

// TestS3_PolicyReadGivesTheErrorOfTheContext: the SDK's own error does not wrap
// it, so the store does.
func TestS3_PolicyReadGivesTheErrorOfTheContext(t *testing.T) {
	source := providerrule.SourceOf[common.LifecyclePolicy](&S3{bucket: "box", svc: &stalledS3Client{}})
	if source == nil {
		t.Fatal("the store has no read with a context")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := source.Read(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Read error = %v, want %v", err, context.DeadlineExceeded)
	}
}

// TestS3_GetPoliciesHasALimit: a read without a context ends too.
func TestS3_GetPoliciesHasALimit(t *testing.T) {
	client := &stalledS3Client{mockS3Client: mockS3Client{lifecycleConfig: &s3.BucketLifecycleConfiguration{}}}
	store := &S3{bucket: "box", svc: client}
	if _, err := store.GetPolicies(); err != nil {
		t.Fatal(err)
	}
	if !client.limited {
		t.Error("GetPolicies called S3 without a deadline")
	}
}
