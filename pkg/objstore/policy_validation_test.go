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

package objstore

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestAddPolicy_RefusesInvalid(t *testing.T) {
	store := initPolicyRecorder(t)
	for name, policy := range map[string]common.LifecyclePolicy{
		"empty ID":       {Prefix: "a/", Retention: time.Hour, Action: "delete"},
		"no action":      {ID: "p", Prefix: "a/", Retention: time.Hour},
		"unknown action": {ID: "p", Prefix: "a/", Retention: time.Hour, Action: "compress"},
		"zero retention": {ID: "p", Prefix: "a/", Action: "delete"},
	} {
		err := AddPolicy("", policy)
		if !errors.Is(err, common.ErrInvalidPolicy) || !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("%s: AddPolicy error = %v, want ErrInvalidPolicy and ErrInvalidArgument", name, err)
		}
	}
	if len(store.policies) != 0 {
		t.Errorf("a refused policy reached the backend: %+v", store.policies)
	}
}

// TestApplyPolicies_SkipsInvalidPolicy: ApplyPolicies acts by no stored policy
// that fails the check, logs each one, and applies the valid policy beside them.
func TestApplyPolicies_SkipsInvalidPolicy(t *testing.T) {
	logs := logcapture.Default(t)
	store := initPolicyRecorder(t)
	keys := map[string]bool{"unnamed/a": true, "compress/a": true, "zero/a": true, "good/a": false}
	for key := range keys {
		if err := store.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	store.policies = []common.LifecyclePolicy{
		{Prefix: "unnamed/", Retention: 1, Action: "delete"},
		{ID: "p-compress", Prefix: "compress/", Retention: 1, Action: "compress"},
		{ID: "p-zero", Prefix: "zero/", Action: "delete"},
		{ID: "p-good", Prefix: "good/", Retention: 1, Action: "delete"},
	}
	time.Sleep(time.Millisecond)

	if _, err := ApplyPolicies(t.Context(), "", nil); err != nil {
		t.Fatal(err)
	}

	for key, want := range keys {
		got, err := store.Exists(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s exists = %v, want %v", key, got, want)
		}
	}
	for id, want := range map[string]bool{`""`: true, "p-compress": true, "p-zero": true, "p-good": false} {
		if got := logs.HasError("policy_id=" + id + " "); got != want {
			t.Errorf("error logged for %s = %v, want %v", id, got, want)
		}
	}
}
