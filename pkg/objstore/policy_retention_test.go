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

package objstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// policyRecorder accepts every policy, so only the facade can refuse one,
// and it can hold policies stored before the check existed.
type policyRecorder struct {
	common.Storage
	policies []common.LifecyclePolicy
}

func (p *policyRecorder) AddPolicy(policy common.LifecyclePolicy) error {
	p.policies = append(p.policies, policy)
	return nil
}

func (p *policyRecorder) GetPolicies() ([]common.LifecyclePolicy, error) { return p.policies, nil }

// DeleteIfUnmodified keeps the conditional delete of the store it wraps.
func (p *policyRecorder) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	cd, ok := p.Storage.(common.ConditionalDeleter)
	if !ok {
		return errors.ErrUnsupported
	}
	return cd.DeleteIfUnmodified(ctx, key, lastModified)
}

func initPolicyRecorder(t *testing.T) *policyRecorder {
	t.Helper()
	store := &policyRecorder{Storage: memory.New()}
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{
		Backends:       map[string]common.Storage{"mem": store},
		DefaultBackend: "mem",
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return store
}

func TestAddPolicy_RefusesBadRetention(t *testing.T) {
	store := initPolicyRecorder(t)
	for _, action := range []string{"delete", "archive"} {
		for _, retention := range []time.Duration{0, -time.Hour} {
			err := AddPolicy("", common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: retention, Action: action})
			if !errors.Is(err, common.ErrInvalidRetention) {
				t.Errorf("AddPolicy(%s, %v) error = %v, want ErrInvalidRetention", action, retention, err)
			}
		}
	}
	if len(store.policies) != 0 {
		t.Errorf("a refused policy reached the backend: %+v", store.policies)
	}
}

// TestAddPolicy_RefusesMarkedPolicy: a policy that does not state its rule in
// full does not reach a backend, also not one that accepts every policy.
func TestAddPolicy_RefusesMarkedPolicy(t *testing.T) {
	store := initPolicyRecorder(t)
	marked := common.LifecyclePolicy{ID: "tagged", Prefix: "a/", Retention: time.Hour, Action: "delete"}
	providerrule.Mark(&marked)
	if err := AddPolicy("", marked); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy error = %v, want ErrProviderOnlyPolicy", err)
	}
	if len(store.policies) != 0 {
		t.Errorf("a refused policy reached the backend: %+v", store.policies)
	}
}

// TestApplyPolicies_SkipsStoredBadRetention checks that ApplyPolicies deletes
// nothing for a stored policy with a bad retention, logs it, and still
// applies the valid policy beside it.
func TestApplyPolicies_SkipsStoredBadRetention(t *testing.T) {
	logs := logcapture.Default(t)
	store := initPolicyRecorder(t)
	for _, key := range []string{"zero/a", "neg/a", "good/a"} {
		if err := store.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	store.policies = []common.LifecyclePolicy{
		{ID: "p-zero", Prefix: "zero/", Action: "delete"},
		{ID: "p-neg", Prefix: "neg/", Retention: -time.Hour, Action: "delete"},
		{ID: "p-good", Prefix: "good/", Retention: 1, Action: "delete"},
	}
	time.Sleep(time.Millisecond)

	if _, err := ApplyPolicies(context.Background(), "", nil); err != nil {
		t.Fatal(err)
	}

	for key, want := range map[string]bool{"zero/a": true, "neg/a": true, "good/a": false} {
		got, err := store.Exists(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s exists = %v, want %v", key, got, want)
		}
	}
	for id, want := range map[string]bool{"p-zero": true, "p-neg": true, "p-good": false} {
		if got := logs.HasError("policy_id=" + id); got != want {
			t.Errorf("error logged for %s = %v, want %v", id, got, want)
		}
	}
}
