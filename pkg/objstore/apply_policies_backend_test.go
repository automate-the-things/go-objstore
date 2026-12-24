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
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestApplyPolicies_ActsOnTheListedBackend: a key that reads as a reference to
// another backend ("other:x") is acted on in the backend that listed it, and
// the object it seems to name stays (#224).
func TestApplyPolicies_ActsOnTheListedBackend(t *testing.T) {
	const key = "other:x"
	ctx := context.Background()
	for _, action := range []string{"delete", "archive"} {
		for _, name := range []string{"", "main"} {
			t.Run(action+"/backend="+name, func(t *testing.T) {
				listed, other := memory.New(), memory.New()
				if err := listed.Put(key, strings.NewReader("listed")); err != nil {
					t.Fatal(err)
				}
				if err := other.Put("x", strings.NewReader("other")); err != nil {
					t.Fatal(err)
				}
				archiver := &recordingArchiver{}
				policy := common.LifecyclePolicy{ID: "p", Retention: 1, Action: action}
				if action == "archive" {
					policy.Destination = archiver
				}
				if err := listed.AddPolicy(policy); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)

				Reset()
				t.Cleanup(Reset)
				if err := Initialize(&FacadeConfig{
					Backends:       map[string]common.Storage{"main": listed, "other": other},
					DefaultBackend: "main",
				}); err != nil {
					t.Fatal(err)
				}

				result, err := ApplyPolicies(ctx, name, func(key, action string, err error) {
					t.Errorf("%s %s: %v", action, key, err)
				})
				if err != nil {
					t.Fatal(err)
				}
				if result.ObjectsProcessed != 1 {
					t.Errorf("ObjectsProcessed = %d, want 1", result.ObjectsProcessed)
				}
				if got, err := other.Exists(ctx, "x"); err != nil || !got {
					t.Errorf("x in the other backend exists = %v, %v, want it kept", got, err)
				}
				got, err := listed.Exists(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if want := action == "archive"; got != want {
					t.Errorf("%s in the listed backend exists = %v, want %v", key, got, want)
				}
				if action == "archive" && !slices.Equal(archiver.keys, []string{key}) {
					t.Errorf("archived %v, want [%s]", archiver.keys, key)
				}
			})
		}
	}
}
