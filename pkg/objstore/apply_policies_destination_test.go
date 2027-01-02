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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// TestApplyPolicies_ArchivesToCurrentDestination: a policy that gets another
// destination while the pass lists archives nothing more in that pass, and to
// that destination in the next one (#224).
func TestApplyPolicies_ArchivesToCurrentDestination(t *testing.T) {
	needsStoreLock(t)
	store, ok := local.New().(*local.Local)
	if !ok {
		t.Fatal("local.New() is not a *local.Local")
	}
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put("logs/a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	before, after := newRecordingArchiver(t), newRecordingArchiver(t)
	policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: 1, Action: "archive", Destination: before}
	if err := store.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)

	hook := &listedHook{Local: store, listed: func() {
		if err := store.RemovePolicy("p"); err != nil {
			t.Error(err)
		}
		policy.Destination = after
		if err := store.AddPolicy(policy); err != nil {
			t.Error(err)
		}
	}}
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"local": hook}, DefaultBackend: "local"}); err != nil {
		t.Fatal(err)
	}

	for pass, want := range []int{0, 1} {
		result, err := ApplyPolicies(context.Background(), "", func(key, action string, err error) {
			t.Errorf("%s %s: %v", action, key, err)
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.ObjectsProcessed != want {
			t.Errorf("pass %d: ObjectsProcessed = %d, want %d", pass, result.ObjectsProcessed, want)
		}
		hook.listed = func() {}
	}
	if len(before.keys) != 0 || !slices.Equal(archivedKeys(after.keys), []string{"logs/a"}) {
		t.Errorf("archived %v to the old destination and %v to the current one", before.keys, after.keys)
	}
}
