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

package mcp

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// newKeepNewestExecutor is a tool executor on a local store.
func newKeepNewestExecutor(t *testing.T) (*ToolExecutor, common.Storage) {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	return createTestToolExecutor(t, store), store
}

// addKeepNewest adds a five-day policy on the sets under db/, with the entries
// of change set.
func addKeepNewest(t *testing.T, executor *ToolExecutor, change map[string]any) error {
	t.Helper()
	args := map[string]any{"id": "keep", "prefix": "db/", "action": "delete", "retention_seconds": float64(432000)}
	maps.Copy(args, change)
	_, err := executor.Execute(t.Context(), toolAddPolicy, args)
	return err
}

// TestExecuteAddPolicy_KeepNewest: a whole number reaches the store. Any other
// count is refused as an invalid argument and leaves the held policy as it is.
func TestExecuteAddPolicy_KeepNewest(t *testing.T) {
	executor, store := newKeepNewestExecutor(t)
	for name, count := range map[string]any{"float64": float64(3), "int64": int64(3), "int": 3} {
		if err := addKeepNewest(t, executor, map[string]any{"keep_newest": count}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
			t.Fatalf("%s: policies = %+v, %v, want one that keeps 3", name, held, err)
		}
	}
	for name, change := range map[string]map[string]any{
		"negative":         {"keep_newest": float64(-1)},
		"negative int":     {"keep_newest": -1},
		"fraction":         {"keep_newest": 1.5},
		"negative part":    {"keep_newest": -0.5},
		"above the range":  {"keep_newest": float64(math.MaxInt32) + 1},
		"far above":        {"keep_newest": 1e30},
		"not a number":     {"keep_newest": math.NaN()},
		"string":           {"keep_newest": "1"},
		"null":             {"keep_newest": nil},
		"prefix not a dir": {"keep_newest": float64(1), "prefix": "db"},
		"overlap":          {"keep_newest": float64(1), "id": "other", "prefix": "db/sub/"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := addKeepNewest(t, executor, change); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("add: %v, want ErrInvalidArgument", err)
			}
			if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
				t.Errorf("policies = %+v, %v, want the one that keeps 3", held, err)
			}
		})
	}
}

// TestListPolicies_KeepNewest: the listing has the count, a listed policy that
// is added again keeps it, and a policy without the setting is listed without
// the field.
func TestListPolicies_KeepNewest(t *testing.T) {
	executor, _ := newKeepNewestExecutor(t)
	change := map[string]any{"keep_newest": float64(3)}
	for _, want := range []any{float64(3), float64(3), nil} {
		if want == nil {
			change = nil
		}
		if err := addKeepNewest(t, executor, change); err != nil {
			t.Fatal(err)
		}
		raw, err := executor.Execute(t.Context(), toolGetPolicies, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		var listed struct {
			Policies []map[string]any `json:"policies"`
		}
		if err := json.Unmarshal([]byte(raw), &listed); err != nil || len(listed.Policies) != 1 {
			t.Fatalf("list: %v, %s, want one policy", err, raw)
		}
		change = listed.Policies[0]
		if got, ok := change["keep_newest"]; got != want || ok != (want != nil) {
			t.Errorf("listed policy = %v, want keep_newest %v", change, want)
		}
	}
}
