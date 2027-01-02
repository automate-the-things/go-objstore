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

package local

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestLocal_AddPolicyRefusesInvalid(t *testing.T) {
	invalid := map[string]common.LifecyclePolicy{
		"empty ID":       {Prefix: "x/", Retention: time.Hour, Action: "delete"},
		"no action":      {ID: "p", Prefix: "x/", Retention: time.Hour},
		"unknown action": {ID: "p", Prefix: "x/", Retention: time.Hour, Action: "compress"},
		"zero retention": {ID: "p", Prefix: "x/", Action: "delete"},
	}
	const noDestination = "archive without a destination"
	for _, manager := range []string{"memory", "persistent"} {
		cases := map[string]common.LifecyclePolicy{}
		for name, policy := range invalid {
			cases[name] = policy
		}
		if manager == "memory" {
			// The file of the persistent manager never keeps a destination.
			cases[noDestination] = common.LifecyclePolicy{ID: "p", Prefix: "x/", Retention: time.Hour, Action: "archive"}
		}
		for name, policy := range cases {
			t.Run(manager+"/"+name, func(t *testing.T) {
				l := new(Local)
				if err := l.Configure(map[string]string{"path": t.TempDir(), "lifecycleManagerType": manager}, noCreds); err != nil {
					t.Fatal(err)
				}
				defer l.Close()
				if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Hour, Action: "delete"}); err != nil {
					t.Fatal(err)
				}

				err := l.AddPolicy(policy)
				if !errors.Is(err, common.ErrInvalidPolicy) || !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("AddPolicy = %v, want ErrInvalidPolicy and ErrInvalidArgument", err)
				}
				got, err := l.GetPolicies()
				if err != nil || len(got) != 1 || got[0].ID != "p" || got[0].Prefix != "a/" || got[0].Action != "delete" {
					t.Errorf("GetPolicies = %+v, %v, want the first policy unchanged", got, err)
				}
			})
		}
	}
}

// TestApplyLifecycle_SkipsInvalidPolicy: the policy file, written by hand, holds
// policies that AddPolicy refuses. The store opens and lists them. A pass acts
// by none of them, logs each one, and applies the valid policy beside them.
func TestApplyLifecycle_SkipsInvalidPolicy(t *testing.T) {
	requireFileLock(t)
	logs := logcapture.Default(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, common.LifecyclePolicyFile), []byte(`{"policies":[
		{"ID":"","Prefix":"unnamed/","Retention":3600000000000,"Action":"delete"},
		{"ID":"p-compress","Prefix":"compress/","Retention":3600000000000,"Action":"compress"},
		{"ID":"p-zero","Prefix":"zero/","Retention":0,"Action":"delete"},
		{"ID":"p-good","Prefix":"good/","Retention":3600000000000,"Action":"delete"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l := persistentStore(t, dir)
	if got, err := l.GetPolicies(); err != nil || len(got) != 4 {
		t.Fatalf("GetPolicies = %+v, %v, want all four policies", got, err)
	}
	keys := map[string]bool{"unnamed/a": true, "compress/a": true, "zero/a": true, "good/a": false}
	for key := range keys {
		if err := l.Put(key, bytes.NewBufferString("x")); err != nil {
			t.Fatal(err)
		}
		ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
	}

	l.processLifecycle(t.Context())

	for key, want := range keys {
		_, err := os.Stat(filepath.Join(dir, key))
		if got := err == nil; got != want {
			t.Errorf("%s exists = %v (%v), want %v", key, got, err, want)
		}
	}
	for id, want := range map[string]bool{`""`: true, "p-compress": true, "p-zero": true, "p-good": false} {
		if got := logs.HasError("policy_id=" + id + " "); got != want {
			t.Errorf("error logged for %s = %v, want %v", id, got, want)
		}
	}
}
