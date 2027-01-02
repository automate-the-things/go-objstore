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
	"log/slog"
	"strings"
	"testing"
	"time"
)

// invalidPolicies are policies that fail one part of ValidateWritable each, by
// the field its error names.
var invalidPolicies = []struct {
	name, field string
	policy      LifecyclePolicy
}{
	{"empty ID", "id", LifecyclePolicy{Prefix: "x/", Retention: time.Hour, Action: "delete"}},
	{"no action", "action", LifecyclePolicy{ID: "no-action", Prefix: "x/", Retention: time.Hour}},
	{"unknown action", "action", LifecyclePolicy{ID: "compress", Prefix: "x/", Retention: time.Hour, Action: "compress"}},
	{"action in upper case", "action", LifecyclePolicy{ID: "upper", Prefix: "x/", Retention: time.Hour, Action: "DELETE"}},
	{"zero retention", "retention", LifecyclePolicy{ID: "zero", Prefix: "x/", Action: "delete"}},
	{"negative retention", "retention", LifecyclePolicy{ID: "negative", Prefix: "x/", Retention: -1, Action: "archive"}},
}

func TestLifecyclePolicy_ValidateWritable(t *testing.T) {
	for _, tt := range invalidPolicies {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.policy.ValidateWritable()
			if !errors.Is(err, ErrInvalidPolicy) || !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("ValidateWritable = %v, want ErrInvalidPolicy and ErrInvalidArgument", err)
			}
			if !strings.Contains(err.Error(), "lifecycle policy "+tt.field) {
				t.Errorf("error %q does not name the field %q", err, tt.field)
			}
			if got := errors.Is(err, ErrInvalidRetention); got != (tt.field == "retention") {
				t.Errorf("errors.Is(%v, ErrInvalidRetention) = %v", err, got)
			}
			if code := Classify(err); code != CodeInvalidArgument {
				t.Errorf("Classify = %v, want CodeInvalidArgument", code)
			}
		})
	}
	for _, action := range []string{"delete", "archive"} {
		policy := LifecyclePolicy{ID: "p", Retention: 1, Action: action}
		if err := policy.ValidateWritable(); err != nil {
			t.Errorf("ValidateWritable with action %q and a retention of one = %v, want nil", action, err)
		}
	}
}

func TestLifecyclePolicy_ValidateDestination(t *testing.T) {
	err := (&LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "archive"}).ValidateDestination()
	if !errors.Is(err, ErrInvalidPolicy) || !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "destination") {
		t.Errorf("ValidateDestination without a destination = %v, want ErrInvalidPolicy and ErrInvalidArgument that name it", err)
	}
	for _, policy := range []LifecyclePolicy{
		{ID: "p", Retention: time.Hour, Action: "delete"},
		{ID: "p", Retention: time.Hour, Action: "archive", Destination: nopArchiver{}},
	} {
		if err := policy.ValidateDestination(); err != nil {
			t.Errorf("ValidateDestination(%+v) = %v, want nil", policy, err)
		}
	}
}

func TestEnforceablePolicies_SkipsEveryInvalidEntry(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	policies := []LifecyclePolicy{{ID: "first", Retention: time.Hour, Action: "delete"}}
	for _, tt := range invalidPolicies {
		policies = append(policies, tt.policy)
	}
	policies = append(policies, LifecyclePolicy{ID: "last", Retention: time.Hour, Action: "archive"})

	got := EnforceablePolicies(t.Context(), policies)
	if len(got) != 2 || got[0].ID != "first" || got[1].ID != "last" {
		t.Errorf("EnforceablePolicies = %+v, want the two valid policies", got)
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != len(invalidPolicies) {
		t.Fatalf("log has %d lines, want one for each invalid policy:\n%s", len(lines), log.String())
	}
	for i, tt := range invalidPolicies {
		id := tt.policy.ID
		if id == "" {
			id = `""`
		}
		if !strings.Contains(lines[i], "level=ERROR") || !strings.Contains(lines[i], "policy_id="+id+" ") {
			t.Errorf("log line %q is not an error that names the policy %s", lines[i], id)
		}
	}
}

func TestPersistentLifecycleManager_AddPolicyRefusesInvalid(t *testing.T) {
	const file = "policies.json"
	for _, tt := range invalidPolicies {
		t.Run(tt.name, func(t *testing.T) {
			fs := newMockFileSystem()
			lm, err := NewPersistentLifecycleManager(fs, file)
			if err != nil {
				t.Fatal(err)
			}
			// It has the ID of the invalid policy, where that one has an ID.
			valid := LifecyclePolicy{ID: "valid", Prefix: "a/", Retention: time.Hour, Action: "delete"}
			if tt.policy.ID != "" {
				valid.ID = tt.policy.ID
			}
			if err := lm.AddPolicy(valid); err != nil {
				t.Fatal(err)
			}
			saved := bytes.Clone(fs.getData(file))

			err = lm.AddPolicy(tt.policy)
			if !errors.Is(err, ErrInvalidPolicy) || !errors.Is(err, ErrInvalidArgument) {
				t.Errorf("AddPolicy = %v, want ErrInvalidPolicy and ErrInvalidArgument", err)
			}
			got, err := lm.GetPolicies()
			if err != nil || len(got) != 1 || !got[0].sameRule(&valid) {
				t.Errorf("GetPolicies = %+v, %v, want the valid policy only", got, err)
			}
			if !bytes.Equal(saved, fs.getData(file)) {
				t.Error("a refused policy changed the policy file")
			}
		})
	}
}
