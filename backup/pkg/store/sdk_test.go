package store

import (
	"context"
	"errors"
	"testing"
	"time"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
)

// silentClient accepts a policy lookup and answers only when it is canceled.
type silentClient struct {
	*fakeClient
}

func (c silentClient) GetPolicies(ctx context.Context, _ string) ([]*objstore.LifecyclePolicy, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestSDKPolicyTimeout asks a server that never answers for its policies.
func TestSDKPolicyTimeout(t *testing.T) {
	t.Parallel()
	s, err := NewSDK(silentClient{newFakeClient()})
	if err != nil {
		t.Fatalf("NewSDK: %v", err)
	}
	if s.policyTimeout != DefaultPolicyTimeout {
		t.Fatalf("policy timeout %s, want %s", s.policyTimeout, DefaultPolicyTimeout)
	}
	s.SetPolicyTimeout(10 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err = s.GetPolicies(ctx, "")
	assertStoreError(t, err, ErrBackend)
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("GetPolicies = %v, %v, want the policy timeout", err, ctx.Err())
	}
	s.SetPolicyTimeout(0)
	if s.policyTimeout != DefaultPolicyTimeout {
		t.Fatalf("policy timeout %s after 0, want %s", s.policyTimeout, DefaultPolicyTimeout)
	}
}
