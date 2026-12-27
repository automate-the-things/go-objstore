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

package lifecycle_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// hidingHolder forwards the calls of a pass to a local store and hides that the
// store can tell revisions. It runs change after each lookup of a policy.
type hidingHolder struct {
	common.Storage
	local  *local.Local
	change func()
}

func (h *hidingHolder) CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error) {
	current, held, err := h.local.CurrentPolicy(policy)
	h.change()
	return current, held, err
}

func (h *hidingHolder) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	return h.local.DeleteIfUnmodified(ctx, key, lastModified)
}

// TestApply_HiddenHolder: a pass over a wrapper that hides the revisions names
// the policy it acts for, and the store looks at it under its removal lock. A
// policy withdrawn after the lookup deletes nothing, also when an equal one was
// added again, and one that stays deletes.
func TestApply_HiddenHolder(t *testing.T) {
	policy := common.LifecyclePolicy{ID: "expire", Prefix: "logs/", Retention: time.Nanosecond, Action: "delete"}
	for _, manager := range []string{"memory", "persistent"} {
		for name, tc := range map[string]struct {
			change func(store *local.Local) error
			kept   bool
		}{
			"stays":     {change: func(*local.Local) error { return nil }},
			"withdrawn": {change: func(store *local.Local) error { return store.RemovePolicy(policy.ID) }, kept: true},
			"added again": {change: func(store *local.Local) error {
				if err := store.RemovePolicy(policy.ID); err != nil {
					return err
				}
				return store.AddPolicy(policy)
			}, kept: true},
		} {
			t.Run(manager+"/"+name, func(t *testing.T) {
				store, ok := local.New().(*local.Local)
				if !ok {
					t.Fatal("local.New() is not a *local.Local")
				}
				if err := store.Configure(map[string]string{
					"path":                 t.TempDir(),
					"lifecycleManagerType": manager,
				}, common.Credentials{}); err != nil {
					t.Fatal(err)
				}
				if err := store.Put("logs/a", strings.NewReader("x")); err != nil {
					t.Fatal(err)
				}
				if err := store.AddPolicy(policy); err != nil {
					t.Fatal(err)
				}
				time.Sleep(10 * time.Millisecond)
				wrapper := &hidingHolder{Storage: store, local: store, change: func() {
					if err := tc.change(store); err != nil {
						t.Error(err)
					}
				}}
				if policyrev.Of[common.LifecyclePolicy](wrapper) != nil {
					t.Fatal("the wrapper tells revisions")
				}
				rules, err := lifecycle.ReadRules(wrapper)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := lifecycle.Apply(t.Context(), wrapper, rules, lifecycle.Options{Backend: "local", PageSize: 10}); err != nil {
					t.Errorf("Apply = %v", err)
				}
				if kept, err := store.Exists(t.Context(), "logs/a"); err != nil || kept != tc.kept {
					t.Errorf("logs/a exists = %v, %v, want %v", kept, err, tc.kept)
				}
			})
		}
	}
}
