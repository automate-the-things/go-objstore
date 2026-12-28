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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// TestApplyPolicies_KeepsObjectWithUnreadableSidecar: a manual pass neither
// deletes nor archives an object whose sidecar gives no age, reports it, and
// acts on the object beside it.
func TestApplyPolicies_KeepsObjectWithUnreadableSidecar(t *testing.T) {
	needsStoreLock(t)
	for _, action := range []string{"delete", "archive"} {
		for _, sidecar := range []string{"{", "{}", "null"} {
			t.Run(action+" "+sidecar, func(t *testing.T) {
				dir := t.TempDir()
				store := local.New()
				if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"logs/a", "logs/b"} {
					if err := store.Put(key, strings.NewReader("x")); err != nil {
						t.Fatal(err)
					}
				}
				sidecars, err := filepath.Glob(filepath.Join(dir, "logs", "a.*"))
				if err != nil || len(sidecars) != 1 {
					t.Fatalf("sidecars of logs/a = %v, %v, want one", sidecars, err)
				}
				if err := os.WriteFile(sidecars[0], []byte(sidecar), 0o600); err != nil {
					t.Fatal(err)
				}
				archiver := newRecordingArchiver(t)
				if err := store.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: 1, Action: action, Destination: archiver}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)

				Reset()
				t.Cleanup(Reset)
				if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"local": store}, DefaultBackend: "local"}); err != nil {
					t.Fatal(err)
				}
				var failed []string
				result, err := ApplyPolicies(context.Background(), "", func(key, _ string, _ error) {
					failed = append(failed, key)
				})
				if err != nil {
					t.Fatal(err)
				}
				if result.ObjectsProcessed != 1 {
					t.Errorf("%d objects processed, want only logs/b", result.ObjectsProcessed)
				}
				if len(failed) != 1 || failed[0] != "logs/a" {
					t.Errorf("reported %v, want logs/a", failed)
				}
				if got, err := store.Exists(context.Background(), "logs/a"); err != nil || !got {
					t.Errorf("logs/a exists = %v, %v, want it kept", got, err)
				}
			})
		}
	}
}
