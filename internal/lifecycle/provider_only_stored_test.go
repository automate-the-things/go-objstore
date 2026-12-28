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

package lifecycle_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// TestProviderOnlyPolicy_IsNotStored reads the policy of a provider's rule and
// adds it to a store with a policy file, which cannot hold the mark. Nothing is
// stored, and a pass over that store deletes nothing.
func TestProviderOnlyPolicy_IsNotStored(t *testing.T) {
	store := local.New()
	if err := store.Configure(map[string]string{
		"path":                 t.TempDir(),
		"lifecycleManagerType": "persistent",
	}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put("logs/a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	read, err := markingStore{id: "tagged"}.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	marked := read[0]
	marked.Retention = time.Nanosecond
	if err := store.AddPolicy(marked); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy = %v, want ErrProviderOnlyPolicy", err)
	}
	if held, err := store.GetPolicies(); err != nil || len(held) != 0 {
		t.Errorf("GetPolicies = %+v, %v, want none", held, err)
	}
	time.Sleep(10 * time.Millisecond)
	rules, err := lifecycle.ReadRules(store)
	if err != nil {
		t.Fatal(err)
	}
	result, err := lifecycle.Apply(t.Context(), store, rules, lifecycle.Options{Backend: "local", PageSize: 10})
	if err != nil || result.ObjectsProcessed != 0 {
		t.Errorf("Apply = %+v, %v, want nothing done", result, err)
	}
	if kept, err := store.Exists(t.Context(), "logs/a"); err != nil || !kept {
		t.Errorf("logs/a exists = %v, %v, want it kept", kept, err)
	}
}
