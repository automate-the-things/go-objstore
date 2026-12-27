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

package local

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// persistentStore opens a store with a policy file on dir, as another process
// would.
func persistentStore(t *testing.T, dir string) *Local {
	t.Helper()
	l, ok := New().(*Local)
	if !ok {
		t.Fatal("New() is not a *Local")
	}
	if err := l.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, noCreds); err != nil {
		t.Fatal(err)
	}
	return l
}

// putAged stores each key with its name as content, two hours old.
func putAged(t *testing.T, l *Local, dir string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if err := l.Put(key, strings.NewReader(key)); err != nil {
			t.Fatal(err)
		}
		ageObject(t, l, dir, key, time.Now().Add(-2*time.Hour))
	}
}

func wantExists(t *testing.T, l *Local, want map[string]bool) {
	t.Helper()
	for key, exists := range want {
		if got, err := l.Exists(context.Background(), key); err != nil || got != exists {
			t.Errorf("%s exists = %v, %v, want %v", key, got, err, exists)
		}
	}
}

// TestProcessLifecycle_FollowsOtherStore: another store on the directory
// changes a policy while a pass runs. The pass deletes nothing more for it.
func TestProcessLifecycle_FollowsOtherStore(t *testing.T) {
	requireFileLock(t)
	policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	longer := policy
	longer.Retention = 24 * time.Hour
	for name, change := range map[string]func(other *Local) error{
		"removed": func(other *Local) error { return other.RemovePolicy("p") },
		"changed": func(other *Local) error { return other.AddPolicy(longer) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			server, other := persistentStore(t, dir), persistentStore(t, dir)
			putAged(t, server, dir, "logs/a", "logs/b", "logs/c")
			if err := server.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			server.afterJudge = func(key string) {
				if key == "logs/b" {
					if err := change(other); err != nil {
						t.Error(err)
					}
				}
			}
			server.processLifecycle(t.Context())
			wantExists(t, server, map[string]bool{"logs/a": false, "logs/b": true, "logs/c": true})
		})
	}
}

// TestProcessLifecycle_PolicyRemovedBetweenPasses: a policy removed by another
// store no longer runs, without a restart.
func TestProcessLifecycle_PolicyRemovedBetweenPasses(t *testing.T) {
	dir := t.TempDir()
	server, other := persistentStore(t, dir), persistentStore(t, dir)
	putAged(t, server, dir, "logs/a")
	if err := server.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := other.RemovePolicy("p"); err != nil {
		t.Fatal(err)
	}
	server.processLifecycle(t.Context())
	wantExists(t, server, map[string]bool{"logs/a": true})
}

// TestProcessLifecycle_UnreadablePolicyFile: a pass that cannot read the
// policies, at its start or before an action, deletes nothing and logs it.
func TestProcessLifecycle_UnreadablePolicyFile(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during=%v", during), func(t *testing.T) {
			logs := logcapture.Default(t)
			dir := t.TempDir()
			l := persistentStore(t, dir)
			putAged(t, l, dir, "logs/a", "logs/b")
			for _, id := range []string{"p", "q"} {
				if err := l.AddPolicy(common.LifecyclePolicy{ID: id, Retention: time.Hour, Action: "delete"}); err != nil {
					t.Fatal(err)
				}
			}
			damage := func() {
				if err := os.WriteFile(filepath.Join(dir, common.LifecyclePolicyFile), []byte("{"), 0o600); err != nil {
					t.Error(err)
				}
			}
			if during {
				l.afterJudge = func(string) { damage() }
			} else {
				damage()
			}
			l.processLifecycle(t.Context())
			wantExists(t, l, map[string]bool{"logs/a": true, "logs/b": true})
			if !logs.HasError("reading policies failed") {
				t.Error("the failed read was not logged")
			}
		})
	}
}

// TestPolicyLock_KeepsEveryChange: stores that change the policy file at the
// same moment lose neither an added policy nor a removal.
func TestPolicyLock_KeepsEveryChange(t *testing.T) {
	const writers = 8
	dir := t.TempDir()
	first := persistentStore(t, dir)
	policy := func(kind string, i int) common.LifecyclePolicy {
		return common.LifecyclePolicy{ID: fmt.Sprintf("%s-%d", kind, i), Prefix: "x/", Retention: time.Hour, Action: "delete"}
	}
	for i := range writers {
		if err := first.AddPolicy(policy("old", i)); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range writers {
		l := persistentStore(t, dir)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.RemovePolicy(policy("old", i).ID); err != nil {
				t.Error(err)
			}
			if err := l.AddPolicy(policy("new", i)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	policies, err := first.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	for i := range policies {
		if !strings.HasPrefix(policies[i].ID, "new-") {
			t.Errorf("removed policy %s is back", policies[i].ID)
		}
	}
	if len(policies) != writers {
		t.Errorf("%d policies, want %d", len(policies), writers)
	}
}

// TestPolicyLock_FileIsNotAnObject: the lock file beside the policy file is
// not listed, cannot be reached by a key and outlives a policy that expires
// the whole store.
func TestPolicyLock_FileIsNotAnObject(t *testing.T) {
	dir := t.TempDir()
	l := persistentStore(t, dir)
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "all", Retention: time.Nanosecond, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	name := ".tmp-" + common.LifecyclePolicyFile + ".lock"
	time.Sleep(time.Millisecond)
	l.processLifecycle(t.Context())
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Errorf("lock file: %v", err)
	}
	if keys, err := l.List(""); err != nil || len(keys) != 0 {
		t.Errorf("List = %v, %v, want no object", keys, err)
	}
	if err := l.Put(name, strings.NewReader("x")); err == nil {
		t.Error("the lock file's name was accepted as a key")
	}
}
