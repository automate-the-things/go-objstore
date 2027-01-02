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

func TestMemory_AddPolicyRefusesInvalid(t *testing.T) {
	for name, policy := range map[string]common.LifecyclePolicy{
		"empty ID":                      {Prefix: "x/", Retention: time.Hour, Action: "delete"},
		"no action":                     {ID: "p", Prefix: "x/", Retention: time.Hour},
		"unknown action":                {ID: "p", Prefix: "x/", Retention: time.Hour, Action: "compress"},
		"zero retention":                {ID: "p", Prefix: "x/", Action: "delete"},
		"archive without a destination": {ID: "p", Prefix: "x/", Retention: time.Hour, Action: "archive"},
	} {
		t.Run(name, func(t *testing.T) {
			m := New()
			if err := m.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			err := m.AddPolicy(policy)
			if !errors.Is(err, common.ErrInvalidPolicy) || !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("AddPolicy = %v, want ErrInvalidPolicy and ErrInvalidArgument", err)
			}
			got, err := m.GetPolicies()
			if err != nil || len(got) != 1 || got[0].ID != "p" || got[0].Prefix != "a/" || got[0].Action != "delete" {
				t.Errorf("GetPolicies = %+v, %v, want the first policy unchanged", got, err)
			}
		})
	}
}

// TestProcess_SkipsInvalidPolicy puts invalid policies straight into the
// manager: a pass acts by none of them, logs each one, and applies the valid
// policy beside them.
func TestProcess_SkipsInvalidPolicy(t *testing.T) {
	logs := logcapture.Default(t)
	m := New().(*Memory)
	keys := map[string]bool{"unnamed/a": true, "compress/a": true, "zero/a": true, "good/a": false}
	for key := range keys {
		if err := m.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	lm := NewLifecycleManager()
	for _, policy := range []common.LifecyclePolicy{
		{Prefix: "unnamed/", Retention: 1, Action: "delete"},
		{ID: "p-compress", Prefix: "compress/", Retention: 1, Action: "compress"},
		{ID: "p-zero", Prefix: "zero/", Action: "delete"},
		{ID: "p-good", Prefix: "good/", Retention: 1, Action: "delete"},
	} {
		lm.policies[policy.ID] = policy
	}
	time.Sleep(time.Millisecond)

	lm.Process(m)

	for key, want := range keys {
		if _, got := m.objects[key]; got != want {
			t.Errorf("%s exists = %v, want %v", key, got, want)
		}
	}
	for id, want := range map[string]bool{`""`: true, "p-compress": true, "p-zero": true, "p-good": false} {
		if got := logs.HasError("policy_id=" + id + " "); got != want {
			t.Errorf("error logged for %s = %v, want %v", id, got, want)
		}
	}
}
