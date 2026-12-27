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

package memory

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestMemory_ProviderOnlyPolicy: a policy that does not state its rule in full
// is not stored, and a manager that holds one does not act by it.
func TestMemory_ProviderOnlyPolicy(t *testing.T) {
	m, ok := New().(*Memory)
	if !ok {
		t.Fatal("New() is not a *Memory")
	}
	if err := m.Put("a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	marked := common.LifecyclePolicy{ID: "tagged", Retention: time.Nanosecond, Action: actionDelete}
	providerrule.Mark(&marked)
	if err := m.AddPolicy(marked); !errors.Is(err, common.ErrProviderOnlyPolicy) {
		t.Errorf("AddPolicy = %v, want ErrProviderOnlyPolicy", err)
	}
	if held, err := m.GetPolicies(); err != nil || len(held) != 0 {
		t.Errorf("GetPolicies = %+v, %v, want none", held, err)
	}

	lm := NewLifecycleManager()
	if err := lm.AddPolicy(marked); !errors.Is(err, common.ErrProviderOnlyPolicy) || len(lm.policies) != 0 {
		t.Errorf("AddPolicy of the manager = %v with %d policies, want ErrProviderOnlyPolicy and none", err, len(lm.policies))
	}
	lm.policies[marked.ID] = marked
	time.Sleep(time.Millisecond)
	lm.Process(m)
	if kept, err := m.Exists(t.Context(), "a"); err != nil || !kept {
		t.Errorf("a exists = %v, %v, want it kept", kept, err)
	}
}
