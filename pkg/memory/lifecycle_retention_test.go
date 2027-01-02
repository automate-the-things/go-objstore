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

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestMemory_AddPolicy_RefusesBadRetention(t *testing.T) {
	m := New()
	if err := m.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"delete", "archive"} {
		for _, retention := range []time.Duration{0, -time.Hour} {
			err := m.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: retention, Action: action})
			if !errors.Is(err, common.ErrInvalidRetention) {
				t.Errorf("AddPolicy(%s, %v) error = %v, want ErrInvalidRetention", action, retention, err)
			}
		}
	}
	got, err := m.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Retention != time.Hour {
		t.Errorf("policies = %+v, want the first policy unchanged", got)
	}
}

// TestLifecycle_Process_SkipsStoredBadRetention puts bad policies straight
// into the manager: a pass deletes nothing for them and still runs the valid
// policy beside them.
func TestLifecycle_Process_SkipsStoredBadRetention(t *testing.T) {
	logs := logcapture.Default(t)
	m := New().(*Memory)
	for _, key := range []string{"zero/a", "neg/a", "good/a"} {
		if err := m.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	lm := NewLifecycleManager()
	lm.policies["p-zero"] = common.LifecyclePolicy{ID: "p-zero", Prefix: "zero/", Action: "delete"}
	lm.policies["p-neg"] = common.LifecyclePolicy{ID: "p-neg", Prefix: "neg/", Retention: -time.Hour, Action: "delete"}
	lm.policies["p-good"] = common.LifecyclePolicy{ID: "p-good", Prefix: "good/", Retention: 1, Action: "delete"}
	time.Sleep(time.Millisecond)

	lm.Process(m)

	for key, want := range map[string]bool{"zero/a": true, "neg/a": true, "good/a": false} {
		if _, got := m.objects[key]; got != want {
			t.Errorf("%s exists = %v, want %v", key, got, want)
		}
	}
	for id, want := range map[string]bool{"p-zero": true, "p-neg": true, "p-good": false} {
		if got := logs.HasError("policy_id=" + id); got != want {
			t.Errorf("error logged for %s = %v, want %v", id, got, want)
		}
	}
}
