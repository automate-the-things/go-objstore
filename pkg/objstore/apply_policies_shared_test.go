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
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// initListedHook makes a local backend with the policy the default of the
// facade. It calls listed once a pass has listed the objects.
func initListedHook(t *testing.T, policy common.LifecyclePolicy, listed func(store *local.Local)) *local.Local {
	t.Helper()
	store, ok := local.New().(*local.Local)
	if !ok {
		t.Fatal("local.New() is not a *local.Local")
	}
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	if err := store.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	Reset()
	t.Cleanup(Reset)
	hook := &listedHook{Local: store, listed: func() { listed(store) }}
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"local": hook}, DefaultBackend: "local"}); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestApplyPolicies_OneCutoff: an object whose retention ends while the pass
// lists stays, as in the CLI's pass.
func TestApplyPolicies_OneCutoff(t *testing.T) {
	needsStoreLock(t)
	const retention = 2 * time.Second
	policy := common.LifecyclePolicy{ID: "expire", Retention: retention, Action: "delete"}
	store := initListedHook(t, policy, func(*local.Local) { time.Sleep(retention + 100*time.Millisecond) })
	if err := store.Put("due", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(retention + 100*time.Millisecond)
	if err := store.Put("later", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}

	result, err := ApplyPolicies(context.Background(), "", nil)
	if err != nil || result.ObjectsProcessed != 1 {
		t.Errorf("ApplyPolicies = %+v, %v, want one object processed", result, err)
	}
	for key, want := range map[string]bool{"due": false, "later": true} {
		if got, err := store.Exists(context.Background(), key); err != nil || got != want {
			t.Errorf("%s exists = %v, %v, want %v", key, got, err, want)
		}
	}
}

// TestApplyPolicies_ChangedPolicyEnds: a policy that is changed while the pass
// runs acts no more, as in the CLI's pass, also when the new rule would delete
// the same object.
func TestApplyPolicies_ChangedPolicyEnds(t *testing.T) {
	policy := common.LifecyclePolicy{ID: "expire", Retention: 1, Action: "delete"}
	store := initListedHook(t, policy, func(store *local.Local) {
		if err := store.RemovePolicy("expire"); err != nil {
			t.Error(err)
		}
		changed := policy
		changed.Retention = 2
		if err := store.AddPolicy(changed); err != nil {
			t.Error(err)
		}
	})
	if err := store.Put("a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)

	result, err := ApplyPolicies(context.Background(), "", nil)
	if err != nil || result.ObjectsProcessed != 0 {
		t.Errorf("ApplyPolicies = %+v, %v, want no object processed", result, err)
	}
	if got, err := store.Exists(context.Background(), "a"); err != nil || !got {
		t.Errorf("a exists = %v, %v, want it kept", got, err)
	}
}
