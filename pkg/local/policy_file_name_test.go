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
	"strconv"
	"strings"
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
// policyFile, checks that a second store on the directory, which has the
// memory manager, refuses every object call on key and lists it nowhere, and
// that a reopened store still holds the policy.
func requirePolicyFileReserved(t *testing.T, policyFile, key string) {
	t.Helper()
	dir := t.TempDir()
	owner := new(Local)
	if err := owner.Configure(policySettings(dir, policyFile), noCreds); err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := owner.AddPolicy(common.LifecyclePolicy{ID: "keep", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key))); err != nil {
		t.Fatalf("policy file: %v", err)
	}

	// The second store knows nothing of the first one's settings.
	l := newMemoryStore(t, dir)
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
	page, err := l.ListWithOptions(ctx, &common.ListOptions{Delimiter: "/"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 1 || len(page.CommonPrefixes) != 0 {
		t.Errorf("ListWithOptions() shows %d objects and the prefixes %v, want one object", len(page.Objects), page.CommonPrefixes)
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
// through a parent segment could leave the directory that is reserved for it,
// so the store does not start with it.
func TestLocal_ConfigureRefusesPolicyFileWithParentSegment(t *testing.T) {
	l := new(Local)
	if err := l.Configure(policySettings(t.TempDir(), "sub/../policies.json"), noCreds); !errors.Is(err, common.ErrInvalidArgument) {
		l.Close()
		t.Fatalf("Configure() = %v, want ErrInvalidArgument", err)
	}
	requirePolicyFileReserved(t, "policies.json", ".tmp-lifecycle/policies.json")
}

// TestLocal_PolicyFileReservedUnderCleanedName: the name a policy file is
// opened under is the name no key can use, however the setting spells it.
func TestLocal_PolicyFileReservedUnderCleanedName(t *testing.T) {
	requirePolicyFileReserved(t, "./conf//policies.json", ".tmp-lifecycle/conf/policies.json")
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

// TestLocal_ConfigurePolicyFileOfOlderRelease: a policy file under the name an
// older release gave it is not read, because a client could have written it.
// The store names both paths and starts once the operator moved the file.
func TestLocal_ConfigurePolicyFileOfOlderRelease(t *testing.T) {
	const former, moved = "conf/policies.json", ".tmp-lifecycle/conf/policies.json"
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	write := func(name, id string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path(name)), 0750); err != nil {
			t.Fatal(err)
		}
		content := `{"policies":[{"ID":"` + id + `","Prefix":"logs/","Retention":3600000000000,"Action":"delete"}]}`
		if err := os.WriteFile(path(name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(former, "keep")

	refused := new(Local)
	err := refused.Configure(policySettings(dir, former), noCreds)
	refused.Close()
	if !errors.Is(err, common.ErrInvalidArgument) {
		t.Fatalf("Configure() = %v, want ErrInvalidArgument", err)
	}
	for _, name := range []string{former, moved} {
		if !strings.Contains(err.Error(), strconv.Quote(name)) {
			t.Errorf("Configure() = %v, want it to name %q", err, name)
		}
	}

	if err := os.MkdirAll(filepath.Dir(path(moved)), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path(former), path(moved)); err != nil {
		t.Fatal(err)
	}
	// With the file in its place, the former name is an ordinary object.
	for range 2 {
		l := new(Local)
		if err := l.Configure(policySettings(dir, former), noCreds); err != nil {
			t.Fatalf("Configure() after the move = %v", err)
		}
		policies, err := l.GetPolicies()
		if err != nil {
			t.Fatal(err)
		}
		if len(policies) != 1 || policies[0].ID != "keep" {
			t.Errorf("policies = %+v, want the one policy \"keep\"", policies)
		}
		if err := l.Put(former, strings.NewReader("an object")); err != nil {
			t.Errorf("Put(%q) = %v", former, err)
		}
		wantContent(t, l, former, "an object")
		l.Close()
	}
}

// TestLocal_ConfigureCustomPolicyFileOnOtherStores: only a file under the
// former name stops the store, not a directory there or an object in the place
// of its parent directory.
func TestLocal_ConfigureCustomPolicyFileOnOtherStores(t *testing.T) {
	for _, key := range []string{"", "conf", "conf/policies.json/obj"} {
		dir := t.TempDir()
		if key != "" {
			seed := newMemoryStore(t, dir)
			if err := seed.Put(key, strings.NewReader("an object")); err != nil {
				t.Fatal(err)
			}
		}
		l := new(Local)
		if err := l.Configure(policySettings(dir, "conf/policies.json"), noCreds); err != nil {
			t.Errorf("Configure() on a store with the object %q = %v", key, err)
		}
		l.Close()
	}
}

// TestLocal_PutBelowPolicyFileRefused: on a fresh store a key below the name
// of a policy file would make a directory there, and a persistent manager
// could not start any more.
func TestLocal_PutBelowPolicyFileRefused(t *testing.T) {
	dir := t.TempDir()
	first := newMemoryStore(t, dir)
	for _, key := range []string{
		common.LifecyclePolicyFile + "/x",
		"./" + common.LifecyclePolicyFile + `\x`,
		common.ReplicationPolicyFile + "/x",
	} {
		if err := first.Put(key, strings.NewReader("an object")); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("Put(%q) = %v, want ErrInvalidArgument", key, err)
		}
		if _, err := first.InitiateMultipartUpload(t.Context(), key, nil); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("InitiateMultipartUpload(%q) = %v, want ErrInvalidArgument", key, err)
		}
	}
	first.Close()

	l := new(Local)
	if err := l.Configure(policySettings(dir, ""), noCreds); err != nil {
		t.Fatalf("Configure() with a persistent manager = %v", err)
	}
	defer l.Close()
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "keep", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatalf("AddPolicy() = %v", err)
	}
	policies, err := l.GetPolicies()
	if err != nil || len(policies) != 1 || policies[0].ID != "keep" {
		t.Errorf("GetPolicies() = %+v, %v; want the one policy \"keep\"", policies, err)
	}
}

// newMemoryStore returns a store on dir with the memory manager.
func newMemoryStore(t *testing.T, dir string) *Local {
	t.Helper()
	l := new(Local)
	if err := l.Configure(map[string]string{"path": dir, "lifecycleManagerType": "memory"}, noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}
