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

//go:build local

package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// TestApplyPoliciesCommand_LocalFollowsPolicyFile: a second manager on the same
// policy file changes it just before the first delete of a pass. A changed policy
// acts on no object, that first one included and also not by its new rule, and a
// policy file the pass cannot read stops it, before the next policy too.
func TestApplyPoliciesCommand_LocalFollowsPolicyFile(t *testing.T) {
	expire := func(prefix string, retention time.Duration) common.LifecyclePolicy {
		return common.LifecyclePolicy{ID: "expire", Prefix: prefix, Retention: retention, Action: "delete"}
	}
	for name, tt := range map[string]struct {
		change func(dir string, other *local.Local) error
		left   []string
		fails  bool
	}{
		"no change": {
			change: func(string, *local.Local) error { return nil },
		},
		"removed": {
			change: func(_ string, other *local.Local) error { return other.RemovePolicy("expire") },
			left:   []string{"logs/a", "logs/b", "logs/c"},
		},
		"longer retention": {
			change: func(_ string, other *local.Local) error { return other.AddPolicy(expire("logs/", time.Hour)) },
			left:   []string{"logs/a", "logs/b", "logs/c"},
		},
		"narrower prefix": {
			change: func(_ string, other *local.Local) error { return other.AddPolicy(expire("logs/c", 1)) },
			left:   []string{"logs/a", "logs/b", "logs/c"},
		},
		"unreadable": {
			change: func(dir string, _ *local.Local) error {
				return os.WriteFile(filepath.Join(dir, common.LifecyclePolicyFile), []byte("{"), 0o600)
			},
			left:  []string{"logs/a", "logs/b", "logs/c", "tmp/a"},
			fails: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			open := func() *local.Local {
				store, ok := local.New().(*local.Local)
				if !ok {
					t.Fatal("local.New() is not a *local.Local")
				}
				if err := store.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
					t.Fatal(err)
				}
				return store
			}
			store, other := &replacedStore{Local: open()}, open()
			keys := []string{"logs/a", "logs/b", "logs/c", "tmp/a"}
			for _, key := range keys {
				if err := store.Put(key, strings.NewReader("old")); err != nil {
					t.Fatal(err)
				}
			}
			for _, policy := range []common.LifecyclePolicy{
				expire("logs/", 1),
				{ID: "tmp", Prefix: "tmp/", Retention: 1, Action: "delete"},
			} {
				if err := store.AddPolicy(policy); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(10 * time.Millisecond)
			// The change comes after the pass chose logs/a and before the store
			// deletes it. The store reads the policy file again first, so logs/a
			// stays.
			store.checked = func(key string) {
				if key != "logs/a" {
					return
				}
				if err := tt.change(dir, other); err != nil {
					t.Error(err)
				}
			}

			ctx := &CommandContext{Storage: store, Config: &Config{Backend: BackendLocal, BackendPath: dir}}
			out, err := printedBy(t, ctx.ApplyPoliciesCommand)
			if (err != nil) != tt.fails {
				t.Errorf("error = %v, want an error: %v", err, tt.fails)
			}
			if strings.Contains(out, "Error ") {
				t.Errorf("printed %q, want no failed action", out)
			}
			var left []string
			for _, key := range keys {
				held, err := store.Exists(context.Background(), key)
				if err != nil {
					t.Fatal(err)
				}
				if held {
					left = append(left, key)
				}
			}
			if !slices.Equal(left, tt.left) {
				t.Errorf("objects left = %v, want %v", left, tt.left)
			}
		})
	}
}
