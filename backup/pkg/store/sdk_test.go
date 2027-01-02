package store

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

// restPolicies asks a REST server that answers body for its policies.
func restPolicies(t *testing.T, body string) ([]*objstore.LifecyclePolicy, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c, err := objstore.NewClient(&objstore.ClientConfig{Protocol: objstore.ProtocolREST, Address: srv.Listener.Addr().String()})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	s, err := NewSDK(c)
	if err != nil {
		t.Fatalf("NewSDK: %v", err)
	}
	return s.GetPolicies(context.Background(), "")
}

// TestSDKPolicyListMalformed has a server leave the policy list out or give a count
// that does not match it. Neither is an empty list.
func TestSDKPolicyListMalformed(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"no list":        `{}`,
		"count too high": `{"count":1,"policies":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := restPolicies(t, body)
			assertStoreError(t, err, ErrBackend)
		})
	}
}

func TestSDKPolicyListEmpty(t *testing.T) {
	t.Parallel()
	if got, err := restPolicies(t, `{"count":0,"policies":[]}`); err != nil || len(got) != 0 {
		t.Fatalf("GetPolicies = %v, %v, want an empty list", got, err)
	}
}
