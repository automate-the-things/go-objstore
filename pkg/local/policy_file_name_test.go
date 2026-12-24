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
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// policySettings configures a persistent lifecycle manager on dir with the
// given policy file.
func policySettings(dir, policyFile string) map[string]string {
	return map[string]string{
		"path":                 dir,
		"lifecycleManagerType": "persistent",
		"lifecyclePolicyFile":  policyFile,
	}
}

// requirePolicyFileReserved adds a policy to a store configured with
// policyFile, checks that every object call on key is refused and that no
// listing shows key, and that a reopened store still holds the policy.
func requirePolicyFileReserved(t *testing.T, policyFile, key string) {
	t.Helper()
	dir := t.TempDir()
	l := new(Local)
	if err := l.Configure(policySettings(dir, policyFile), noCreds); err != nil {
		t.Fatal(err)
	}
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "keep", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Put("other", bytes.NewBufferString("payload")); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	body := func() *bytes.Buffer { return bytes.NewBufferString(`{"policies":[]}`) }
	calls := map[string]func() error{
		"Put":             func() error { return l.Put(key, body()) },
		"PutWithMetadata": func() error { return l.PutWithMetadata(ctx, key, body(), &common.Metadata{ContentType: "text/plain"}) },
		"UpdateMetadata":  func() error { return l.UpdateMetadata(ctx, key, &common.Metadata{ContentType: "text/plain"}) },
		"Delete":          func() error { return l.Delete(key) },
		"Get":             func() error { _, err := l.Get(key); return err },
		"GetMetadata":     func() error { _, err := l.GetMetadata(ctx, key); return err },
		"Exists":          func() error { _, err := l.Exists(ctx, key); return err },
		"DeleteIfUnmodified": func() error {
			return l.DeleteIfUnmodified(ctx, key, time.Now())
		},
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("%s(%q) = %v, want ErrInvalidArgument", name, key, err)
		}
	}
	keys, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "other" {
		t.Errorf("List() = %v, want only \"other\"", keys)
	}
	l.Close()

	reopened := new(Local)
	if err := reopened.Configure(policySettings(dir, policyFile), noCreds); err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	policies, err := reopened.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(policies) != 1 || policies[0].ID != "keep" {
		t.Errorf("policies after reopening = %+v, want the one policy \"keep\"", policies)
	}
}

// TestLocal_ConfigureRefusesPolicyFileWithParentSegment: a policy file named
// through a parent segment would be opened under one name and reserved under
// another, so the store does not start with it.
func TestLocal_ConfigureRefusesPolicyFileWithParentSegment(t *testing.T) {
	l := new(Local)
	if err := l.Configure(policySettings(t.TempDir(), "sub/../policies.json"), noCreds); !errors.Is(err, common.ErrInvalidArgument) {
		l.Close()
		t.Fatalf("Configure() = %v, want ErrInvalidArgument", err)
	}
	requirePolicyFileReserved(t, "policies.json", "policies.json")
}

// TestLocal_PolicyFileReservedUnderCleanedName: the name a policy file is
// opened under is the name no key can use, however the setting spells it.
func TestLocal_PolicyFileReservedUnderCleanedName(t *testing.T) {
	requirePolicyFileReserved(t, "./conf//policies.json", "conf/policies.json")
}

// TestLocal_ConfigureRefusesSidecarPolicyFile: a policy file named like the
// metadata sidecar of an object would be overwritten by a PUT of that object.
func TestLocal_ConfigureRefusesSidecarPolicyFile(t *testing.T) {
	l := new(Local)
	if err := l.Configure(policySettings(t.TempDir(), "logs.metadata.json"), noCreds); !errors.Is(err, common.ErrInvalidArgument) {
		l.Close()
		t.Fatalf("Configure() = %v, want ErrInvalidArgument", err)
	}
}
