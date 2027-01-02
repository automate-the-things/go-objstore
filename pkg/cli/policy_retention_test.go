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

package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

func TestAddPolicyCommand_RefusesBadRetention(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		for _, days := range []string{"0", "-1", "30abc", "106752", "9223372036854775808"} {
			t.Run(action+"/"+days, func(t *testing.T) {
				storage := newMockLifecycleStorage()
				ctx := &CommandContext{Storage: storage, Config: &Config{Backend: "local"}}
				err := ctx.AddPolicyCommand("p", "logs/", days, action, "0")
				if err == nil || !strings.Contains(err.Error(), "retention-days") {
					t.Errorf("error = %v, want one naming retention-days", err)
				}
				if len(storage.policies) != 0 {
					t.Errorf("stored %+v", storage.policies)
				}
			})
		}
	}
}

func TestAddPolicyCommand_StoresDays(t *testing.T) {
	storage := newMockLifecycleStorage()
	ctx := &CommandContext{Storage: storage, Config: &Config{Backend: "local"}}
	if err := ctx.AddPolicyCommand("p", "logs/", "30", "delete", "0"); err != nil {
		t.Fatal(err)
	}
	if len(storage.policies) != 1 || storage.policies[0].Retention != 720*time.Hour {
		t.Errorf("policies = %+v, want one with 720h", storage.policies)
	}
}

// TestAddPolicyCommand_KeepNewest: a count that is not a whole number from 0 to
// 2147483647, or that the policy cannot have, is refused before the policy
// reaches the store. Local mode stores a good one.
func TestAddPolicyCommand_KeepNewest(t *testing.T) {
	for name, tt := range map[string]struct{ prefix, action, count, want string }{
		"negative":         {"db/", "delete", "-1", "keep-newest"},
		"trailing letter":  {"db/", "delete", "1x", "keep-newest"},
		"empty":            {"db/", "delete", "", "keep-newest"},
		"fraction":         {"db/", "delete", "1.5", "keep-newest"},
		"above int32":      {"db/", "delete", "2147483648", "keep-newest"},
		"prefix not a dir": {"db", "delete", "1", "prefix"},
		"archive":          {"db/", "archive", "1", "action"},
	} {
		t.Run(name, func(t *testing.T) {
			storage := newMockLifecycleStorage()
			ctx := &CommandContext{Storage: storage, Config: &Config{Backend: "local"}}
			err := ctx.AddPolicyCommand("p", tt.prefix, "5", tt.action, tt.count)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one naming %q", err, tt.want)
			}
			if len(storage.policies) != 0 {
				t.Errorf("stored %+v", storage.policies)
			}
		})
	}

	dir := t.TempDir()
	open := func() *CommandContext {
		store := local.New()
		if err := store.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
			t.Fatal(err)
		}
		return &CommandContext{Storage: store, Config: &Config{Backend: "local"}}
	}
	if err := open().AddPolicyCommand("p", "db/", "5", "delete", "2"); err != nil {
		t.Fatal(err)
	}
	// A second store reads the policy file, as the next command does.
	policies, err := open().ListPoliciesCommand()
	if err != nil || len(policies) != 1 || policies[0].KeepNewest != 2 {
		t.Errorf("policies = %+v, %v; want one that keeps 2", policies, err)
	}
}

// TestApplyPoliciesCommand_SkipsStoredBadRetention checks that the CLI's own
// pass deletes nothing for a stored policy with a bad retention, logs it, and
// still applies the valid policy beside it.
func TestApplyPoliciesCommand_SkipsStoredBadRetention(t *testing.T) {
	logs := logcapture.Default(t)
	storage := newMockLifecycleStorage()
	for _, key := range []string{"zero/a", "neg/a", "good/a"} {
		storage.data[key] = []byte("x")
	}
	storage.policies = []common.LifecyclePolicy{
		{ID: "p-zero", Prefix: "zero/", Action: "delete"},
		{ID: "p-neg", Prefix: "neg/", Retention: -time.Hour, Action: "delete"},
		{ID: "p-good", Prefix: "good/", Retention: 1, Action: "delete"},
	}
	ctx := &CommandContext{Storage: storage, Config: &Config{Backend: "local"}}
	if err := ctx.ApplyPoliciesCommand(); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{"zero/a": true, "neg/a": true, "good/a": false} {
		if _, got := storage.data[key]; got != want {
			t.Errorf("%s exists = %v, want %v", key, got, want)
		}
	}
	for id, want := range map[string]bool{"p-zero": true, "p-neg": true, "p-good": false} {
		if got := logs.HasError("policy_id=" + id); got != want {
			t.Errorf("error logged for %s = %v, want %v", id, got, want)
		}
	}
	if err := storage.policies[0].ValidateRetention(); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("ValidateRetention = %v, want ErrInvalidArgument", err)
	}
}
