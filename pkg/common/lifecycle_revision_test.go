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
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"
)

// revisionArchiver is a destination that can be told from another by name.
type revisionArchiver struct{ name string }

func (revisionArchiver) Put(string, io.Reader) error { return nil }

func revisionPolicy(destination Archiver) LifecyclePolicy {
	return LifecyclePolicy{ID: "a", Prefix: "a/", Retention: time.Hour, Action: "archive", Destination: destination}
}

// addRevision adds policy with lm and returns the revision the file then holds.
func addRevision(t *testing.T, fs *mockFileSystem, lm *PersistentLifecycleManager, policy LifecyclePolicy) string {
	t.Helper()
	if err := lm.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	revision := storedRevision(t, fs)
	if revision == "" {
		t.Fatal("the policy file holds no revision for the added policy")
	}
	return revision
}

// storedRevision reads the revision of policy a from the policy file itself.
func storedRevision(t *testing.T, fs *mockFileSystem) string {
	t.Helper()
	var file struct {
		Policies []struct {
			ID       string
			Revision string `json:"revision"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(fs.getData("policies.json"), &file); err != nil {
		t.Fatal(err)
	}
	for _, p := range file.Policies {
		if p.ID == "a" {
			return p.Revision
		}
	}
	t.Fatal("the policy file does not hold policy a")
	return ""
}

// wantDestination checks the destination of policy a, both as GetPolicies
// lists it and as CurrentPolicy gives it to a pass.
func wantDestination(t *testing.T, step string, lm *PersistentLifecycleManager, want Archiver) {
	t.Helper()
	policies, err := lm.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for i := range policies {
		if policies[i].ID != "a" {
			continue
		}
		listed = true
		if policies[i].Destination != want {
			t.Errorf("%s: GetPolicies gives destination %v, want %v", step, policies[i].Destination, want)
		}
	}
	if !listed {
		t.Errorf("%s: GetPolicies does not list the policy", step)
	}
	asked := revisionPolicy(nil)
	current, ok, err := CurrentPolicy(lm, &asked)
	if err != nil || !ok || current.Destination != want {
		t.Errorf("%s: CurrentPolicy = %+v, %v, %v, want destination %v", step, current, ok, err, want)
	}
}

// TestPersistentLifecycleManager_ReplacedPolicyUnbindsDestination checks that
// of two managers that add one policy with different destinations only the
// last one has a destination for it.
func TestPersistentLifecycleManager_ReplacedPolicyUnbindsDestination(t *testing.T) {
	fs := newMockFileSystem()
	first, second := refreshManager(t, fs), refreshManager(t, fs)
	toFirst, toSecond := revisionArchiver{"first"}, revisionArchiver{"second"}

	one := addRevision(t, fs, first, revisionPolicy(toFirst))
	wantDestination(t, "first add, first manager", first, toFirst)
	wantDestination(t, "first add, second manager", second, nil)

	two := addRevision(t, fs, second, revisionPolicy(toSecond))
	wantDestination(t, "replaced, first manager", first, nil)
	wantDestination(t, "replaced, second manager", second, toSecond)

	three := addRevision(t, fs, first, revisionPolicy(toFirst))
	wantDestination(t, "added again, first manager", first, toFirst)
	wantDestination(t, "added again, second manager", second, nil)

	four := addRevision(t, fs, first, revisionPolicy(toFirst))
	wantDestination(t, "equal add, first manager", first, toFirst)

	if one == two || two == three || one == three || three == four {
		t.Errorf("revisions %q, %q, %q, %q, want a new one with each add", one, two, three, four)
	}
}

// TestPersistentLifecycleManager_RevisionOfOtherPoliciesStays checks that only
// an add or a removal of the policy itself, once saved, ends its revision.
func TestPersistentLifecycleManager_RevisionOfOtherPoliciesStays(t *testing.T) {
	destination := revisionArchiver{"first"}

	t.Run("another policy", func(t *testing.T) {
		fs := newMockFileSystem()
		first, second := refreshManager(t, fs), refreshManager(t, fs)
		revision := addRevision(t, fs, first, revisionPolicy(destination))
		for _, lm := range []*PersistentLifecycleManager{first, second} {
			if err := lm.AddPolicy(refreshPolicy("b")); err != nil {
				t.Fatal(err)
			}
			if err := lm.RemovePolicy("b"); err != nil {
				t.Fatal(err)
			}
		}
		if got := storedRevision(t, fs); got != revision {
			t.Errorf("revision = %q, want %q as added", got, revision)
		}
		wantDestination(t, "another policy changed", first, destination)
	})

	t.Run("removed and added by another manager", func(t *testing.T) {
		fs := newMockFileSystem()
		first, second := refreshManager(t, fs), refreshManager(t, fs)
		revision := addRevision(t, fs, first, revisionPolicy(destination))
		if err := second.RemovePolicy("a"); err != nil {
			t.Fatal(err)
		}
		if got := addRevision(t, fs, second, revisionPolicy(nil)); got == revision {
			t.Errorf("revision %q came back after a remove and an add", got)
		}
		wantDestination(t, "removed and added", first, nil)
	})

	t.Run("file of an earlier release", func(t *testing.T) {
		fs := newMockFileSystem()
		first := refreshManager(t, fs)
		addRevision(t, fs, first, revisionPolicy(destination))
		fs.setData("policies.json", []byte(
			`{"policies": [{"ID": "a", "Prefix": "a/", "Retention": 3600000000000, "Action": "archive", "Destination": null}]}`))
		wantDestination(t, "no revision, same manager", first, nil)
		wantDestination(t, "no revision, new manager", refreshManager(t, fs), nil)
	})

	t.Run("failed save", func(t *testing.T) {
		fs := newMockFileSystem()
		first := refreshManager(t, fs)
		revision := addRevision(t, fs, first, revisionPolicy(destination))
		first.fs = &renameErrFS{inner: fs}
		if err := first.AddPolicy(revisionPolicy(revisionArchiver{"other"})); !errors.Is(err, errFS) {
			t.Fatalf("AddPolicy error = %v, want errFS", err)
		}
		if err := first.RemovePolicy("a"); !errors.Is(err, errFS) {
			t.Fatalf("RemovePolicy error = %v, want errFS", err)
		}
		if got := storedRevision(t, fs); got != revision {
			t.Errorf("revision = %q, want %q as before the failed saves", got, revision)
		}
		wantDestination(t, "failed save", first, destination)
	})
}
