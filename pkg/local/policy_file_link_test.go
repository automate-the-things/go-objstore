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
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// objectPolicies is a policy document that a client stored as an object.
const objectPolicies = `{"policies":[{"ID":"object","Prefix":"","Retention":1,"Action":"delete"}]}`

// linkedPolicyFiles are the places of a policy file, and the link from there to
// the object "rules" in the store's root.
var linkedPolicyFiles = map[string]struct{ setting, target string }{
	"default file": {"", "rules"},
	"custom file":  {"conf/policies.json", "../../rules"},
}

// linkTo puts a symlink to target in the place of name, which is below dir.
func linkTo(t *testing.T, dir, name, target string) {
	t.Helper()
	link := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(link), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.FromSlash(target), link); err != nil {
		t.Skipf("needs symbolic links: %v", err)
	}
}

// putRules stores the object "rules" and returns the check that its data stays.
func putRules(t *testing.T, dir string) func() {
	t.Helper()
	if err := newMemoryStore(t, dir).Put("rules", strings.NewReader(objectPolicies)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if data, err := os.ReadFile(filepath.Join(dir, "rules")); err != nil || string(data) != objectPolicies {
			t.Errorf("the object = %q, %v; want it unchanged", data, err)
		}
	}
}

// TestPolicyFileLink_RefusedAtTheStart: a store whose policy file is a link to
// an object does not start with the rules of that object.
func TestPolicyFileLink_RefusedAtTheStart(t *testing.T) {
	for name, file := range linkedPolicyFiles {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			wantObject := putRules(t, dir)
			policyFile, err := common.PolicyFileName(file.setting)
			if err != nil {
				t.Fatal(err)
			}
			linkTo(t, dir, policyFile, file.target)

			l := new(Local)
			defer l.Close()
			if err := l.Configure(policySettings(dir, file.setting), noCreds); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("Configure() = %v, want ErrInvalidArgument", err)
			}
			wantObject()
		})
	}
}

// TestPolicyFileLink_RefusedAfterTheStart: a link that takes the place of the
// policy file of a running store gives it no rules, and a change does not write
// through it.
func TestPolicyFileLink_RefusedAfterTheStart(t *testing.T) {
	for name, file := range linkedPolicyFiles {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			wantObject := putRules(t, dir)
			l := openPolicyStoreAt(t, dir, file.setting)
			keep := common.LifecyclePolicy{ID: "keep", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
			if err := l.AddPolicy(keep); err != nil {
				t.Fatal(err)
			}
			linkTo(t, dir, l.policyFile, file.target)

			if policies, err := l.GetPolicies(); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("GetPolicies() = %+v, %v; want ErrInvalidArgument", policies, err)
			}
			if _, _, err := l.CurrentPolicy(&keep); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("CurrentPolicy() = %v, want ErrInvalidArgument", err)
			}
			if err := l.AddPolicy(keep); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("AddPolicy() = %v, want ErrInvalidArgument", err)
			}
			if err := l.RemovePolicy("keep"); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("RemovePolicy() = %v, want ErrInvalidArgument", err)
			}
			wantObject()
		})
	}
}

// TestPolicyFileLink_StagingAndLockFile: a link in the place of the staging file
// or of the lock file is refused too, before the object it leads to is emptied.
func TestPolicyFileLink_StagingAndLockFile(t *testing.T) {
	for name, linked := range map[string]func(policyFile string) string{
		"staging file": common.PolicyStagingName,
		"lock file":    policyLockName,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			wantObject := putRules(t, dir)
			l := openPolicyStoreAt(t, dir, "")
			linkTo(t, dir, linked(l.policyFile), "rules")

			policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
			if err := l.AddPolicy(policy); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("AddPolicy() = %v, want ErrInvalidArgument", err)
			}
			wantObject()
		})
	}
}

// TestPolicyFileLink_LeadsNowhere: an open that may create the file creates none
// where the link leads.
func TestPolicyFileLink_LeadsNowhere(t *testing.T) {
	dir := t.TempDir()
	linkTo(t, dir, "file", "target")
	lfs := &localFileSystem{root: openTestRoot(t, dir)}
	if file, err := lfs.openFile("file", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("openFile() = %v, %v; want ErrInvalidArgument", file, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "target")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file the link leads to: %v, want none", err)
	}
}

// TestPolicyFileLink_ReplacedDuringTheOpen: the check after the open tells that
// the name has another file, a link or nothing by then.
func TestPolicyFileLink_ReplacedDuringTheOpen(t *testing.T) {
	for name, test := range map[string]struct {
		replace func(t *testing.T, dir string)
		want    error
	}{
		"the same file": {func(*testing.T, string) {}, nil},
		"a link to the open file": {func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, "file"), filepath.Join(dir, "other")); err != nil {
				t.Fatal(err)
			}
			linkTo(t, dir, "file", "other")
		}, common.ErrInvalidArgument},
		"another file": {func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "new"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "file")); err != nil {
				t.Skipf("the platform keeps the name of an open file: %v", err)
			}
		}, errPolicyFileReplaced},
		"nothing": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "file")); err != nil {
				t.Skipf("the platform keeps the name of an open file: %v", err)
			}
		}, errPolicyFileReplaced},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			lfs := &localFileSystem{root: openTestRoot(t, dir)}
			file, err := lfs.openFile("file", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = file.Close() }()
			test.replace(t, dir)
			if err := lfs.requireNamed("file", file); !errors.Is(err, test.want) {
				t.Errorf("requireNamed() = %v, want %v", err, test.want)
			}
		})
	}
}

// openPolicyStoreAt opens a store on dir with a persistent lifecycle manager.
func openPolicyStoreAt(t *testing.T, dir, policyFile string) *Local {
	t.Helper()
	l := new(Local)
	t.Cleanup(l.Close)
	if err := l.Configure(policySettings(dir, policyFile), noCreds); err != nil {
		t.Fatal(err)
	}
	return l
}
