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
	"io"
	"testing"
	"time"
)

// refreshManager opens a persistent manager on fs, as another process would.
func refreshManager(t *testing.T, fs FileSystem) *PersistentLifecycleManager {
	t.Helper()
	lm, err := NewPersistentLifecycleManager(fs, "policies.json")
	if err != nil {
		t.Fatal(err)
	}
	return lm
}

// policyIDs returns the IDs GetPolicies reports, in its order.
func policyIDs(t *testing.T, lm *PersistentLifecycleManager) string {
	t.Helper()
	policies, err := lm.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	ids := ""
	for i := range policies {
		ids += policies[i].ID + " "
	}
	return ids
}

func refreshPolicy(id string) LifecyclePolicy {
	return LifecyclePolicy{ID: id, Prefix: id + "/", Retention: time.Hour, Action: "delete"}
}

// TestPersistentLifecycleManager_FollowsOtherManager checks that a manager
// sees what another one on the same file changed, and that its own changes
// never bring back a policy the other one removed.
func TestPersistentLifecycleManager_FollowsOtherManager(t *testing.T) {
	fs := newMockFileSystem()
	server, cli := refreshManager(t, fs), refreshManager(t, fs)
	for _, id := range []string{"a", "b"} {
		if err := server.AddPolicy(refreshPolicy(id)); err != nil {
			t.Fatal(err)
		}
	}
	if got := policyIDs(t, cli); got != "a b " {
		t.Errorf("the second manager sees %q, want both policies", got)
	}
	if err := cli.RemovePolicy("a"); err != nil {
		t.Fatal(err)
	}
	if got := policyIDs(t, server); got != "b " {
		t.Errorf("the first manager still sees %q, want only b", got)
	}
	if err := server.AddPolicy(refreshPolicy("c")); err != nil {
		t.Fatal(err)
	}
	if err := server.RemovePolicy("b"); err != nil {
		t.Fatal(err)
	}
	if got := policyIDs(t, refreshManager(t, fs)); got != "c " {
		t.Errorf("the file holds %q, want only c", got)
	}

	if err := fs.Remove("policies.json"); err != nil {
		t.Fatal(err)
	}
	if got := policyIDs(t, server); got != "" {
		t.Errorf("without a file the manager sees %q, want none", got)
	}
}

// TestPersistentLifecycleManager_UnreadableFileIsAnError checks that a policy
// file that no longer parses gives an error, never the set read earlier, and
// that no change is written over it.
func TestPersistentLifecycleManager_UnreadableFileIsAnError(t *testing.T) {
	for _, damaged := range []string{"", "{\"policies\": [", "[]"} {
		fs := newMockFileSystem()
		lm := refreshManager(t, fs)
		if err := lm.AddPolicy(refreshPolicy("a")); err != nil {
			t.Fatal(err)
		}
		fs.setData("policies.json", []byte(damaged))

		if got, err := lm.GetPolicies(); err == nil || len(got) != 0 {
			t.Errorf("%q: GetPolicies = %+v, %v, want an error and no policy", damaged, got, err)
		}
		if err := lm.AddPolicy(refreshPolicy("b")); err == nil {
			t.Errorf("%q: AddPolicy succeeded", damaged)
		}
		if err := lm.RemovePolicy("a"); err == nil {
			t.Errorf("%q: RemovePolicy succeeded", damaged)
		}
		if got := fs.getData("policies.json"); !bytes.Equal(got, []byte(damaged)) {
			t.Errorf("%q: the file was overwritten with %q", damaged, got)
		}
	}
}

type refreshArchiver struct{}

func (refreshArchiver) Put(string, io.Reader) error { return nil }

// TestPersistentLifecycleManager_KeepsDestinationOfSamePolicy checks that the
// destination registered in this process, which the file cannot hold, stays
// with its policy, and is not given to a policy another process changed.
func TestPersistentLifecycleManager_KeepsDestinationOfSamePolicy(t *testing.T) {
	fs := newMockFileSystem()
	server, cli := refreshManager(t, fs), refreshManager(t, fs)
	policy := LifecyclePolicy{ID: "a", Prefix: "a/", Retention: time.Hour, Action: "archive", Destination: refreshArchiver{}}
	if err := server.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	if err := cli.AddPolicy(refreshPolicy("b")); err != nil {
		t.Fatal(err)
	}
	got, err := server.GetPolicies()
	if err != nil || len(got) != 2 || got[0].Destination == nil || got[1].Destination != nil {
		t.Fatalf("policies = %+v, %v, want a with its destination and b without", got, err)
	}
	if got, err := cli.GetPolicies(); err != nil || len(got) != 2 || got[0].Destination != nil {
		t.Errorf("the other manager has %+v, %v, want no destination", got, err)
	}

	policy.Prefix, policy.Destination = "", nil
	if err := cli.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	if got, err := server.GetPolicies(); err != nil || len(got) != 2 || got[0].Prefix != "" || got[0].Destination != nil {
		t.Errorf("policies = %+v, %v, want the changed policy without a destination", got, err)
	}
}
