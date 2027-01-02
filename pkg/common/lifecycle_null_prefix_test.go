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

package common_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// noPrefixPolicies are policy files with a delete rule that names no prefix.
// Read as the empty prefix, each would be a rule for the whole store.
var noPrefixPolicies = map[string]string{
	"null":           `{"policies":[{"ID":"p","Prefix":null,"Retention":1,"Action":"delete"}]}`,
	"null lowercase": `{"policies":[{"ID":"p","prefix":null,"Retention":1,"Action":"delete"}]}`,
	"null last":      `{"policies":[{"ID":"p","Prefix":"logs/","Prefix":null,"Retention":1,"Action":"delete"}]}`,
	"missing":        `{"policies":[{"ID":"p","Retention":1,"Action":"delete"}]}`,
}

// runLifecycleStore opens a store on dir whose scheduled pass runs every few
// milliseconds.
func runLifecycleStore(t *testing.T, dir string) (common.Storage, error) {
	t.Helper()
	l := local.New()
	err := l.Configure(map[string]string{
		"path":                 dir,
		"lifecycleManagerType": "persistent",
		"runLifecycle":         "true",
		"lifecycleInterval":    "5ms",
	}, common.Credentials{})
	if closer, ok := l.(interface{ Close() }); ok {
		t.Cleanup(closer.Close)
	}
	return l, err
}

// TestPersistentLifecycleManager_RefusesPolicyWithoutPrefix checks that a
// policy file with such a rule is refused when a store opens and while one
// runs, and that no object goes.
func TestPersistentLifecycleManager_RefusesPolicyWithoutPrefix(t *testing.T) {
	for name, document := range noPrefixPolicies {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, common.LifecyclePolicyFile)
			store, err := runLifecycleStore(t, dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Put("unrelated/a", bytes.NewBufferString("x")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(document), 0o600); err != nil {
				t.Fatal(err)
			}

			// The running store reads the file at every pass.
			time.Sleep(100 * time.Millisecond)
			if policies, err := store.GetPolicies(); err == nil {
				t.Errorf("GetPolicies = %+v, want an error", policies)
			}
			// A store that starts on the file does not open.
			if _, err := runLifecycleStore(t, dir); err == nil {
				t.Error("a store opened on the policy file")
			} else if !strings.Contains(err.Error(), `"p"`) || !strings.Contains(err.Error(), common.LifecyclePolicyFile) {
				t.Errorf("error %q names neither the policy nor the file", err)
			}
			time.Sleep(100 * time.Millisecond)
			if _, err := os.Stat(filepath.Join(dir, "unrelated", "a")); err != nil {
				t.Errorf("the unrelated object is gone: %v", err)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != document {
				t.Errorf("the policy file holds %q, %v, want it unchanged", got, err)
			}
		})
	}
}

// TestPersistentLifecycleManager_KeepsEmptyPrefix guards the empty string,
// which covers the whole store.
func TestPersistentLifecycleManager_KeepsEmptyPrefix(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, common.LifecyclePolicyFile),
		[]byte(`{"policies":[{"ID":"p","Prefix":"","Retention":3600000000000,"Action":"delete","revision":"r"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := runLifecycleStore(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	policies, err := store.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(policies) != 1 || policies[0].ID != "p" || policies[0].Prefix != "" ||
		policies[0].Retention != time.Hour || policies[0].Action != "delete" {
		t.Errorf("policies = %+v, want the one of the file", policies)
	}
}
