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

package storagefs_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

func newLocalStorageFS(t *testing.T) *storagefs.StorageFS {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	return storagefs.New(store)
}

// TestNewLifecycleFileSystem_PolicyRoundTrip builds the policy manager over a
// StorageFS as the documentation shows. The local store refuses the staging
// names, so the save works only when ReplacesInPlace is forwarded.
func TestNewLifecycleFileSystem_PolicyRoundTrip(t *testing.T) {
	fs := newLocalStorageFS(t)

	manager, err := common.NewPersistentLifecycleManager(storagefs.NewLifecycleFileSystem(fs), "policies.json")
	if err != nil {
		t.Fatalf("NewPersistentLifecycleManager: %v", err)
	}
	policy := common.LifecyclePolicy{ID: "old-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	if err := manager.AddPolicy(policy); err != nil {
		t.Fatalf("AddPolicy: %v", err)
	}

	second, err := common.NewPersistentLifecycleManager(storagefs.NewLifecycleFileSystem(fs), "policies.json")
	if err != nil {
		t.Fatalf("second NewPersistentLifecycleManager: %v", err)
	}
	policies, err := second.GetPolicies()
	if err != nil {
		t.Fatalf("GetPolicies: %v", err)
	}
	if len(policies) != 1 || policies[0].ID != policy.ID || policies[0].Prefix != policy.Prefix ||
		policies[0].Retention != policy.Retention || policies[0].Action != policy.Action {
		t.Fatalf("policies of the second manager = %+v, want only %+v", policies, policy)
	}
}

func TestNewLifecycleFileSystem_ForwardsReplacesInPlace(t *testing.T) {
	adapter := storagefs.NewLifecycleFileSystem(newLocalStorageFS(t))
	if ifs, ok := adapter.(common.InPlaceFileSystem); !ok || !ifs.ReplacesInPlace() {
		t.Fatal("the adapter does not declare ReplacesInPlace")
	}
}

// TestNewLifecycleFileSystem_OpenError: a failed open returns a nil file, not
// an interface that holds a nil one.
func TestNewLifecycleFileSystem_OpenError(t *testing.T) {
	f, err := storagefs.NewLifecycleFileSystem(newLocalStorageFS(t)).OpenFile("missing.json", os.O_RDONLY, 0)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenFile error = %v, want os.ErrNotExist", err)
	}
	if f != nil {
		t.Fatalf("OpenFile file = %v, want nil", f)
	}
}

func TestNewLifecycleFileSystem_Nil(t *testing.T) {
	if _, err := common.NewPersistentLifecycleManager(storagefs.NewLifecycleFileSystem(nil), ""); !errors.Is(err, common.ErrFileSystemNil) {
		t.Fatalf("manager over a nil StorageFS: error = %v, want ErrFileSystemNil", err)
	}
}
