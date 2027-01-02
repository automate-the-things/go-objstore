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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

const otherCasePolicyFile = ".Lifecycle-Policies.json"

// openPolicyStore opens a store on dir with setting as its policy file.
func openPolicyStore(t *testing.T, dir, setting string) (common.Storage, error) {
	t.Helper()
	l := local.New()
	err := l.Configure(map[string]string{
		"path":                 dir,
		"lifecycleManagerType": "persistent",
		"lifecyclePolicyFile":  setting,
	}, common.Credentials{})
	if closer, ok := l.(interface{ Close() }); ok {
		t.Cleanup(closer.Close)
	}
	return l, err
}

// TestPolicyFile_LetterCaseIsOneFile: a server that names the default policy
// file in another letter case and a CLI that uses the default share one file,
// so a policy removed through one is gone in the other.
func TestPolicyFile_LetterCaseIsOneFile(t *testing.T) {
	dir := t.TempDir()
	server, err := openPolicyStore(t, dir, otherCasePolicyFile)
	if err != nil {
		t.Fatal(err)
	}
	cli, err := openPolicyStore(t, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "a/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if got, err := cli.GetPolicies(); err != nil || len(got) != 1 {
		t.Errorf("the CLI sees %+v, %v, want the policy of the server", got, err)
	}
	if err := cli.RemovePolicy("p"); err != nil {
		t.Fatal(err)
	}
	if got, err := server.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("the server sees %+v, %v after the removal, want none", got, err)
	}
}

// TestPolicyFile_OtherCaseIsRefused: a store that holds the policy file of an
// earlier release under another letter case does not open, whichever spelling
// is configured and whether or not the default file exists, and no file
// changes. Once the file is renamed the store opens with its policies.
func TestPolicyFile_OtherCaseIsRefused(t *testing.T) {
	const document = `{"policies":[{"ID":"p","Prefix":"a/","Retention":3600000000000,"Action":"delete"}]}`
	for _, both := range []bool{false, true} {
		for _, setting := range []string{"", otherCasePolicyFile} {
			dir := t.TempDir()
			other := filepath.Join(dir, otherCasePolicyFile)
			file := filepath.Join(dir, common.LifecyclePolicyFile)
			if err := os.WriteFile(other, []byte(document), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(file); err == nil {
				t.Skip("the file system ignores letter case")
			}
			if both {
				if err := os.WriteFile(file, []byte(`{"policies":[]}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := openPolicyStore(t, dir, setting)
			if !errors.Is(err, common.ErrInvalidArgument) || !strings.Contains(err.Error(), otherCasePolicyFile) ||
				!strings.Contains(err.Error(), common.LifecyclePolicyFile) {
				t.Errorf("both=%v setting %q: error = %v, want ErrInvalidArgument naming both files", both, setting, err)
			}
			if got, err := os.ReadFile(other); err != nil || string(got) != document {
				t.Errorf("both=%v setting %q: the old file holds %q, %v", both, setting, got, err)
			}

			if err := os.Rename(other, file); err != nil {
				t.Fatal(err)
			}
			store, err := openPolicyStore(t, dir, setting)
			if err != nil {
				t.Fatalf("both=%v setting %q: after the rename: %v", both, setting, err)
			}
			if got, err := store.GetPolicies(); err != nil || len(got) != 1 || got[0].ID != "p" {
				t.Errorf("both=%v setting %q: policies = %+v, %v, want p", both, setting, got, err)
			}
		}
	}
}
