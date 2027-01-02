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

package rest

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// putDaysOld stores objects that are days old in the local store in dir.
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

// TestApplyPolicies_KeepsNewestSets: with every set past the retention, the
// apply call removes the older sets and leaves the newest complete one whole.
func TestApplyPolicies_KeepsNewestSets(t *testing.T) {
	dir := t.TempDir()
	router, store := newKeepNewestRouter(t, dir)
	putDaysOld(t, store, dir, 9, "db/1/_COMPLETE", "db/1/a", "db/1/m/deep")
	putDaysOld(t, store, dir, 7, "db/2/_COMPLETE", "db/2/a", "db/2/m/deep")
	putDaysOld(t, store, dir, 6, "db/3/a")
	if w := sendJSON(t, router, http.MethodPost, "/api/v1/policies", keepNewestBody+`,"keep_newest":1}`); w.Code != http.StatusCreated {
		t.Fatalf("add: status %d, body %s", w.Code, w.Body)
	}
	if w := sendJSON(t, router, http.MethodPost, "/api/v1/policies/apply", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"objects_processed":4`) {
		t.Errorf("apply: status %d, body %s, want 4 objects processed", w.Code, w.Body)
	}
	keys, err := store.List("")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	if want := []string{"db/2/_COMPLETE", "db/2/a", "db/2/m/deep"}; !slices.Equal(keys, want) {
		t.Errorf("objects left: %q, want %q", keys, want)
	}
}
