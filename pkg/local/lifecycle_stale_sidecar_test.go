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
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// staleSidecarStore puts key, ages it past the policy's retention and backdates
// its sidecar file, so data written later is newer than the sidecar.
func staleSidecarStore(t *testing.T, key string) (*Local, string) {
	t.Helper()
	dir := t.TempDir()
	l := new(Local)
	if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	policy := common.LifecyclePolicy{ID: "expire-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	if err := l.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(key, bytes.NewBufferString("old")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	ageObject(t, l, dir, key, old)
	if err := os.Chtimes(filepath.Join(dir, key)+metadataSuffix, old, old); err != nil {
		t.Fatal(err)
	}
	return l, dir
}

// publishData replaces key's data the way another instance does before it
// saves the sidecar: the data file is new, the sidecar is still the old one.
func publishData(t *testing.T, dir, key string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, key), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertData(t *testing.T, dir, key, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		t.Fatalf("%s: replacement data was expired: %v", key, err)
	}
	if string(got) != want {
		t.Fatalf("%s: data = %q, want %q", key, got, want)
	}
}

// The scheduled pass keeps data published after its sidecar, as between
// another writer's data publication and its metadata save, or after a failed
// metadata save.
func TestLocal_ScheduledPassKeepsDataNewerThanSidecar(t *testing.T) {
	key := "logs/replaced.txt"
	l, dir := staleSidecarStore(t, key)
	publishData(t, dir, key)

	l.processLifecycle()

	assertData(t, dir, key, "new")
}

// The replacement lands after the walk judged the old sidecar expired and
// before expiry re-checks the object under the key lock.
func TestLocal_ScheduledPassKeepsDataPublishedDuringPass(t *testing.T) {
	key := "logs/racing.txt"
	l, dir := staleSidecarStore(t, key)
	l.expiryHook = func(k string) {
		if k == key {
			publishData(t, dir, k)
		}
	}

	l.processLifecycle()

	assertData(t, dir, key, "new")
}

// A sidecar written after its data still lets an expired object go.
func TestLocal_ScheduledPassExpiresObjectWithCurrentSidecar(t *testing.T) {
	key := "logs/expired.txt"
	l, dir := staleSidecarStore(t, key)
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, key), old, old); err != nil {
		t.Fatal(err)
	}

	l.processLifecycle()

	if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		t.Fatalf("%s: expired object kept, stat err = %v", key, err)
	}
}
