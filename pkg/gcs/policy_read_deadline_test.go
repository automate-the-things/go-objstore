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

//go:build gcpstorage

package gcs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"

	"cloud.google.com/go/storage"
)

// slowAnswer is how long a stalled call takes, so that a reader that waits for
// it gets an answer and the test fails without a hang.
const slowAnswer = 2 * time.Second

// stalledBucket answers Attrs slowly, or at the end of its context.
type stalledBucket struct {
	fakeBucket
	calls   int
	limited bool // the context has a deadline
	ended   bool // the context ended during the call
}

func (b *stalledBucket) Attrs(ctx context.Context) (*storage.BucketAttrs, error) {
	b.calls++
	_, b.limited = ctx.Deadline()
	select {
	case <-ctx.Done():
		b.ended = true
		return nil, ctx.Err()
	case <-time.After(slowAnswer):
		return &storage.BucketAttrs{}, nil
	}
}

type stalledClient struct{ b *stalledBucket }

func (c stalledClient) Bucket(string) gcsBucket { return c.b }

// TestGCS_PolicyReadEndsWithTheCaller: the read of a pass ends with its context,
// in the call of GCS and in the wait for a policy change.
func TestGCS_PolicyReadEndsWithTheCaller(t *testing.T) {
	for name, tc := range map[string]struct {
		locked bool
		calls  int
	}{
		"call of GCS":   {calls: 1},
		"policy change": {locked: true},
	} {
		t.Run(name, func(t *testing.T) {
			bucket := &stalledBucket{}
			store := &GCS{client: stalledClient{bucket}, bucket: "b"}
			if tc.locked {
				store.policiesMutex.Lock()
				time.AfterFunc(slowAnswer, store.policiesMutex.Unlock)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			if _, err := lifecycle.ReadRulesContext(ctx, store); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("ReadRulesContext error = %v, want %v", err, context.DeadlineExceeded)
			}
			if bucket.calls != tc.calls || bucket.ended != (tc.calls > 0) {
				t.Errorf("%d calls, ended with the context: %v, want %d and %v", bucket.calls, bucket.ended, tc.calls, tc.calls > 0)
			}
		})
	}
}

// TestGCS_GetPoliciesHasALimit: a read without a context ends too.
func TestGCS_GetPoliciesHasALimit(t *testing.T) {
	bucket := &stalledBucket{}
	store := &GCS{client: stalledClient{bucket}, bucket: "b"}
	if _, err := store.GetPolicies(); err != nil {
		t.Fatal(err)
	}
	if !bucket.limited {
		t.Error("GetPolicies called GCS without a deadline")
	}
}
