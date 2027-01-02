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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package serverconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

// openScheduled opens the local store of cfg as objstore-server does.
func openScheduled(t *testing.T, cfg *Config) common.Storage {
	t.Helper()
	store, err := factory.NewStorage(cfg.Backend, cfg.StorageSettings(), common.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeStore(t, store) })
	return store
}

func closeStore(t *testing.T, store common.Storage) {
	t.Helper()
	closer, ok := store.(interface{ Close() })
	if !ok {
		t.Fatalf("%T has no Close", store)
	}
	closer.Close()
}

// putDaysOld stores objects that are days old.
func putDaysOld(t *testing.T, store common.Storage, dir string, days int, keys ...string) {
	t.Helper()
	when := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	sidecar, err := json.Marshal(&common.Metadata{Size: 1, LastModified: when})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if err := store.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, key)
		if err := os.WriteFile(path+common.MetadataSuffix, sidecar, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLifecycle_KeepNewestOnSchedule: with the default settings the schedule of
// a server keeps the newest complete set, and the count survives a restart.
func TestLifecycle_KeepNewestOnSchedule(t *testing.T) {
	cfg := Defaults()
	cfg.Path = t.TempDir()
	cfg.Lifecycle.Interval = 100 * time.Millisecond
	store := openScheduled(t, &cfg)
	putDaysOld(t, store, cfg.Path, 9, "db/1/_COMPLETE", "db/1/a", "db/1/m/deep")
	putDaysOld(t, store, cfg.Path, 8, "db/2/_COMPLETE", "db/2/a", "db/2/m/deep")
	putDaysOld(t, store, cfg.Path, 7, "db/3/_COMPLETE", "db/3/a", "db/3/m/deep")
	putDaysOld(t, store, cfg.Path, 6, "db/4/a")

	objstore.Reset()
	t.Cleanup(objstore.Reset)
	if err := objstore.Initialize(&objstore.FacadeConfig{
		Backends:       map[string]common.Storage{"default": store},
		DefaultBackend: "default",
	}); err != nil {
		t.Fatal(err)
	}
	policy := common.LifecyclePolicy{ID: "keep", Prefix: "db/", Retention: 5 * 24 * time.Hour, Action: "delete", KeepNewest: 1}
	if err := objstore.AddPolicy("", policy); err != nil {
		t.Fatal(err)
	}

	want := []string{"db/3/_COMPLETE", "db/3/a", "db/3/m/deep"}
	deadline := time.Now().Add(time.Minute)
	for {
		keys, err := store.List("db/")
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(keys)
		if slices.Equal(keys, want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("objects left: %q, want %q", keys, want)
		}
		time.Sleep(20 * time.Millisecond)
	}

	closeStore(t, store)
	reopened := openScheduled(t, &cfg)
	held, err := reopened.GetPolicies()
	if err != nil || len(held) != 1 || held[0] != policy {
		t.Errorf("GetPolicies() after a restart = %+v, %v, want %+v", held, err, policy)
	}
	time.Sleep(5 * cfg.Lifecycle.Interval)
	keys, err := reopened.List("db/")
	slices.Sort(keys)
	if err != nil || !slices.Equal(keys, want) {
		t.Errorf("objects left after a restart: %q, %v, want %q", keys, err, want)
	}
}
