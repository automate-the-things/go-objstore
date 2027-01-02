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

package serverconfig

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

// TestLifecycle_DefaultsExpireByAgeAndPrefixAcrossRestart: the default settings
// of a server, with a short interval, give a store whose schedule deletes the
// old objects under the prefix of a policy and nothing else. The store built
// again from the same settings does the same, and the policy is not added again.
func TestLifecycle_DefaultsExpireByAgeAndPrefixAcrossRestart(t *testing.T) {
	cfg := Defaults()
	cfg.Path = t.TempDir()
	cfg.Lifecycle.Interval = 50 * time.Millisecond
	for _, start := range []string{"first start", "restart"} {
		store, err := factory.NewStorage(cfg.Backend, cfg.StorageSettings(), common.Credentials{})
		if err != nil {
			t.Fatalf("%s: %v", start, err)
		}
		closer, ok := store.(interface{ Close() })
		if !ok {
			t.Fatalf("%T has no Close", store)
		}
		t.Cleanup(closer.Close)

		// Objects without a sidecar have the age of their file. Each is renamed
		// into place, so no pass finds an old one with a new time.
		now := time.Now()
		for key, modified := range map[string]time.Time{
			"tmp/new": now, "keep/old": now.Add(-48 * time.Hour), "tmp/old": now.Add(-48 * time.Hour),
		} {
			staged, name := filepath.Join(t.TempDir(), "object"), filepath.Join(cfg.Path, key)
			if err := errors.Join(
				os.WriteFile(staged, []byte("x"), 0o600),
				os.Chtimes(staged, modified, modified),
				os.MkdirAll(filepath.Dir(name), 0o700),
				os.Rename(staged, name),
			); err != nil {
				t.Fatal(err)
			}
		}
		if start == "first start" {
			policy := common.LifecyclePolicy{ID: "expire-tmp", Prefix: "tmp/", Retention: 24 * time.Hour, Action: "delete"}
			if err := store.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
		}

		exists := func(key string) bool {
			_, err := os.Stat(filepath.Join(cfg.Path, key))
			return err == nil
		}
		for deadline := now.Add(30 * time.Second); exists("tmp/old"); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: no pass deleted tmp/old", start)
			}
		}
		closer.Close() // waits for the pass under way
		for _, key := range []string{"tmp/new", "keep/old"} {
			if !exists(key) {
				t.Errorf("%s: %s is gone, want it kept", start, key)
			}
		}
	}
}
