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

package common

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// keepPolicy is a five-day delete policy on prefix that keeps n sets.
func keepPolicy(id, prefix string, n int) LifecyclePolicy {
	return LifecyclePolicy{ID: id, Prefix: prefix, Retention: 5 * 24 * time.Hour, Action: "delete", KeepNewest: n}
}

// badKeepNewest are policies that ValidateKeepNewest refuses beside a held
// policy "held" that keeps one set under "backups/db/".
var badKeepNewest = map[string]func(p *LifecyclePolicy){
	"negative count":     func(p *LifecyclePolicy) { p.KeepNewest = -1 },
	"archive action":     func(p *LifecyclePolicy) { p.Action = "archive" },
	"zero retention":     func(p *LifecyclePolicy) { p.Retention = 0 },
	"negative retention": func(p *LifecyclePolicy) { p.Retention = -time.Hour },
	"no closing slash":   func(p *LifecyclePolicy) { p.Prefix = "other" },
	"contains a held":    func(p *LifecyclePolicy) { p.Prefix = "backups/" },
	"whole store":        func(p *LifecyclePolicy) { p.Prefix = "" },
	"equals a held":      func(p *LifecyclePolicy) { p.Prefix = "backups/db/" },
	"inside a held":      func(p *LifecyclePolicy) { p.Prefix = "backups/db/daily/" },
}

func TestValidateKeepNewest(t *testing.T) {
	held := []LifecyclePolicy{
		{ID: "plain", Retention: time.Hour, Action: "delete"},
		keepPolicy("held", "backups/db/", 1),
	}
	for name, spoil := range badKeepNewest {
		t.Run(name, func(t *testing.T) {
			policy := keepPolicy("new", "other/", 1)
			spoil(&policy)
			err := ValidateKeepNewest(policy, held)
			if !errors.Is(err, ErrInvalidPolicy) || !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("error is %v, want ErrInvalidPolicy and ErrInvalidArgument", err)
			}
			if !strings.Contains(err.Error(), `"new"`) || strings.Contains(err.Error(), "nil") {
				t.Errorf("error %q does not name the policy, or speaks of a nil one", err)
			}
			if overlaps := strings.HasPrefix(policy.Prefix, "backups/") || policy.Prefix == ""; overlaps &&
				!strings.Contains(err.Error(), `"held"`) {
				t.Errorf("error %q does not name the held policy", err)
			}

			policy.KeepNewest = 0
			if err := ValidateKeepNewest(policy, held); err != nil {
				t.Errorf("the same policy without the setting: %v", err)
			}
		})
	}
	for _, policy := range []LifecyclePolicy{
		keepPolicy("new", "other/", 3),
		keepPolicy("held", "backups/db/", 2), // takes the place of the held one
		keepPolicy("held", "", 2),
	} {
		if err := ValidateKeepNewest(policy, held); err != nil {
			t.Errorf("%+v is refused: %v", policy, err)
		}
	}
}

func TestRefuseKeepNewest(t *testing.T) {
	err := RefuseKeepNewest(keepPolicy("p", "b/", 1), "s3")
	if !errors.Is(err, ErrInvalidPolicy) || !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), "s3") {
		t.Errorf("error is %v, want one that names s3 and wraps ErrInvalidPolicy and ErrNotSupported", err)
	}
	if err := RefuseKeepNewest(keepPolicy("p", "b/", -1), "s3"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("error for a negative count is %v, want ErrInvalidArgument", err)
	}
	if err := RefuseKeepNewest(keepPolicy("p", "b", 0), "s3"); err != nil {
		t.Errorf("a policy without the setting is refused: %v", err)
	}
}

// TestEnforceablePolicies_KeepNewest checks that a pass gets no policy whose
// count it cannot apply.
func TestEnforceablePolicies_KeepNewest(t *testing.T) {
	good := keepPolicy("good", "a/", 1)
	got := EnforceablePolicies(t.Context(), []LifecyclePolicy{
		keepPolicy("negative", "b/", -1), good, keepPolicy("slash", "c", 1),
	})
	if !slices.Equal(got, []LifecyclePolicy{good}) {
		t.Errorf("policies are %+v, want only %q", got, good.ID)
	}
}

// TestCurrentPolicy_KeepNewestChanged checks that a policy whose count changed
// is another rule, so a pass that began with the old count stops.
func TestCurrentPolicy_KeepNewestChanged(t *testing.T) {
	lm, err := NewPersistentLifecycleManager(newMockFileSystem(), "")
	if err != nil {
		t.Fatal(err)
	}
	began := keepPolicy("p", "b/", 1)
	if err := lm.AddPolicy(began); err != nil {
		t.Fatal(err)
	}
	if _, held, err := CurrentPolicy(lm, &began); err != nil || !held {
		t.Fatalf("held = %v, %v, want the policy", held, err)
	}
	if err := lm.AddPolicy(keepPolicy("p", "b/", 2)); err != nil {
		t.Fatal(err)
	}
	if _, held, err := CurrentPolicy(lm, &began); err != nil || held {
		t.Errorf("held = %v, %v, want false after the count changed", held, err)
	}
}

func TestPersistentLifecycleManager_AddPolicyRefusesBadKeepNewest(t *testing.T) {
	files := newMockFileSystem()
	lm, err := NewPersistentLifecycleManager(files, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := lm.AddPolicy(keepPolicy("held", "backups/db/", 1)); err != nil {
		t.Fatal(err)
	}
	before := slices.Clone(files.getData(LifecyclePolicyFile))
	for name, spoil := range badKeepNewest {
		t.Run(name, func(t *testing.T) {
			policy := keepPolicy("new", "other/", 1)
			spoil(&policy)
			if err := lm.AddPolicy(policy); !errors.Is(err, ErrInvalidPolicy) || !errors.Is(err, ErrInvalidArgument) {
				t.Errorf("error is %v, want ErrInvalidPolicy and ErrInvalidArgument", err)
			}
			if after := files.getData(LifecyclePolicyFile); !bytes.Equal(before, after) {
				t.Errorf("the policy file changed to %s", after)
			}
			held, err := lm.GetPolicies()
			if err != nil || len(held) != 1 || held[0].ID != "held" {
				t.Errorf("policies are %+v, %v, want only the held one", held, err)
			}
		})
	}
}

func TestPersistentLifecycleManager_KeepNewestSurvivesReload(t *testing.T) {
	files := newMockFileSystem()
	lm, err := NewPersistentLifecycleManager(files, "")
	if err != nil {
		t.Fatal(err)
	}
	want := keepPolicy("p", "b/", 3)
	if err := lm.AddPolicy(want); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewPersistentLifecycleManager(files, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := reloaded.GetPolicies()
	if err != nil || !slices.Equal(got, []LifecyclePolicy{want}) {
		t.Errorf("policies are %+v, %v, want %+v", got, err, want)
	}
}

// TestPersistentLifecycleManager_LoadsFileWithoutKeepNewest checks that a file
// without the setting loads, and that saving such a policy writes no setting.
func TestPersistentLifecycleManager_LoadsFileWithoutKeepNewest(t *testing.T) {
	files := newMockFileSystem()
	files.setData(LifecyclePolicyFile, []byte(
		`{"policies":[{"ID":"p","Prefix":"logs","Retention":3600000000000,"Action":"delete","Destination":null}]}`))
	lm, err := NewPersistentLifecycleManager(files, "")
	if err != nil {
		t.Fatal(err)
	}
	want := LifecyclePolicy{ID: "p", Prefix: "logs", Retention: time.Hour, Action: "delete"}
	got, err := lm.GetPolicies()
	if err != nil || !slices.Equal(got, []LifecyclePolicy{want}) {
		t.Fatalf("policies are %+v, %v, want %+v", got, err, want)
	}
	if err := lm.AddPolicy(keepPolicy("q", "b/", 0)); err != nil {
		t.Fatal(err)
	}
	if data := files.getData(LifecyclePolicyFile); bytes.Contains(data, []byte("KeepNewest")) {
		t.Errorf("the file has the setting although no policy does: %s", data)
	}
}

// TestPersistentLifecycleManager_RefusesFileWithBadKeepNewest checks that a
// file no AddPolicy could have written is refused by name.
func TestPersistentLifecycleManager_RefusesFileWithBadKeepNewest(t *testing.T) {
	for name, policies := range map[string]string{
		"negative": `{"ID":"p","Prefix":"b/","Retention":1,"Action":"delete","KeepNewest":-1}`,
		"no slash": `{"ID":"p","Prefix":"b","Retention":1,"Action":"delete","KeepNewest":1}`,
		"overlap": `{"ID":"p","Prefix":"b/","Retention":1,"Action":"delete","KeepNewest":1},` +
			`{"ID":"q","Prefix":"b/c/","Retention":1,"Action":"delete","KeepNewest":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			files := newMockFileSystem()
			files.setData(LifecyclePolicyFile, []byte(`{"policies":[`+policies+`]}`))
			_, err := NewPersistentLifecycleManager(files, "")
			if !errors.Is(err, ErrInvalidPolicy) || !strings.Contains(err.Error(), LifecyclePolicyFile) {
				t.Errorf("error is %v, want ErrInvalidPolicy with the name of the file", err)
			}
		})
	}
}
