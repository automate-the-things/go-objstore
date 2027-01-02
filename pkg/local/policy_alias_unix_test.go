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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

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

// forgedPolicies is a policy document that an object writer would like to have
// in the place of the store's own.
const forgedPolicies = `{"policies":[{"ID":"forged","Prefix":"","Retention":1,"Action":"delete"}]}`

// policyAliases are the ways a link in the store gives a policy file a second
// name that common.ValidateKey accepts.
var policyAliases = map[string]struct {
	setting string // lifecyclePolicyFile
	link    string // the name of the link
	target  string // what it leads to, relative to the link
	key     string // the second name of the policy file
}{
	"default file, link to the root":            {"", "alias", ".", "alias/.lifecycle-policies.json"},
	"default file, other letter case":           {"", "alias", ".", "alias/.Lifecycle-Policies.json"},
	"default file, link below a directory":      {"", "sub/alias", "..", "sub/alias/.lifecycle-policies.json"},
	"custom file, link to its directory":        {"conf/policies.json", "alias", ".tmp-lifecycle/conf", "alias/policies.json"},
	"custom file, link above its directory":     {"conf/policies.json", "alias", ".tmp-lifecycle", "alias/conf/policies.json"},
	"custom file, its directory is a link":      {"conf/policies.json", ".tmp-lifecycle", "config", "config/conf/policies.json"},
	"custom file, a directory of its is a link": {"conf/policies.json", ".tmp-lifecycle/conf", "../config", "config/policies.json"},
}

// makeLink makes the link name below dir, and what it leads to when that is
// another directory of the store.
func makeLink(t *testing.T, dir, name, target string) {
	t.Helper()
	link := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(link), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(filepath.Dir(link), filepath.FromSlash(target)), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.FromSlash(target), link); err != nil {
		t.Fatal(err)
	}
}

// openPolicyStore opens a store on dir with a persistent lifecycle manager.
func openPolicyStore(t *testing.T, dir, policyFile string) *Local {
	t.Helper()
	l := new(Local)
	if err := l.Configure(policySettings(dir, policyFile), noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

// addKept adds a policy and returns the function that checks that the policy
// file still is what the store wrote then.
func addKept(t *testing.T, l *Local, dir string) func(after string) {
	t.Helper()
	mustAddPolicy(t, l, common.LifecyclePolicy{ID: "keep", Prefix: "logs/", Retention: time.Hour, Action: "delete"})
	file := filepath.Join(dir, filepath.FromSlash(l.policyFile))
	saved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return func(after string) {
		t.Helper()
		now, err := os.ReadFile(file)
		if err != nil || string(now) != string(saved) {
			t.Fatalf("policy file after %s = %q, %v; want it unchanged", after, now, err)
		}
	}
}

// TestPolicyAlias_ObjectCallsRefused: no object call changes a policy file under
// another spelling of its directory, in the store that has the policies and in
// one with other settings.
func TestPolicyAlias_ObjectCallsRefused(t *testing.T) {
	for name, alias := range policyAliases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			makeLink(t, dir, alias.link, alias.target)
			owner := openPolicyStore(t, dir, alias.setting)
			wantKept := addKept(t, owner, dir)

			stores := map[string]*Local{"owner": owner, "other settings": newMemoryStore(t, dir)}
			ctx := t.Context()
			for who, l := range stores {
				for call, do := range map[string]func() error{
					"Put": func() error { return l.Put(alias.key, strings.NewReader(forgedPolicies)) },
					"PutWithMetadata": func() error {
						return l.PutWithMetadata(ctx, alias.key, strings.NewReader(forgedPolicies), &common.Metadata{})
					},
					"UpdateMetadata":     func() error { return l.UpdateMetadata(ctx, alias.key, &common.Metadata{}) },
					"Delete":             func() error { return l.Delete(alias.key) },
					"DeleteIfUnmodified": func() error { return l.DeleteIfUnmodified(ctx, alias.key, time.Now()) },
					"deleteLocked":       func() error { return l.deleteLocked(alias.key) },
					"InitiateMultipartUpload": func() error {
						_, err := l.InitiateMultipartUpload(ctx, alias.key, nil)
						return err
					},
				} {
					if err := do(); !errors.Is(err, common.ErrInvalidArgument) {
						t.Errorf("%s, %s(%q) = %v, want ErrInvalidArgument", who, call, alias.key, err)
					}
					wantKept(who + ", " + call)
				}
			}
			if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(alias.key)) + metadataSuffix); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("sidecar beside the policy file: %v, want none", err)
			}
		})
	}
}

// TestPolicyAlias_DirectoryLeadsToTheRoot: no store takes a policy file whose
// directory is the store's root itself, because its name there is that of an
// object. A store with other settings, which cannot know the file, takes no
// object either.
func TestPolicyAlias_DirectoryLeadsToTheRoot(t *testing.T) {
	for name, tt := range map[string]struct {
		setting string      // lifecyclePolicyFile
		links   [][2]string // name and target of each link
		key     string      // the name the policy file would have
	}{
		"the directory":            {"policies.json", [][2]string{{policyDir, "."}}, "policies.json"},
		"a directory in it":        {"conf/policies.json", [][2]string{{policyDir + "/conf", ".."}}, "policies.json"},
		"a directory it leads to":  {"conf/policies.json", [][2]string{{policyDir, "config"}, {"config/conf", ".."}}, "policies.json"},
		"a directory of the root":  {"conf/policies.json", [][2]string{{policyDir, "."}}, "conf/policies.json"},
		"for another policy file":  {"policies.json", [][2]string{{policyDir + "/conf", ".."}}, "policies.json"},
		"for the default file too": {"", [][2]string{{policyDir, "."}}, "policies.json"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for _, link := range tt.links {
				makeLink(t, dir, link[0], link[1])
			}
			owner := new(Local)
			t.Cleanup(owner.Close)
			if err := owner.Configure(policySettings(dir, tt.setting), noCreds); !errors.Is(err, common.ErrInvalidArgument) || !strings.Contains(err.Error(), policyDir) {
				t.Errorf("Configure() = %v, want ErrInvalidArgument that names %s", err, policyDir)
			}

			other := newMemoryStore(t, dir)
			ctx := t.Context()
			for call, do := range map[string]func() error{
				"Put":    func() error { return other.Put(tt.key, strings.NewReader(forgedPolicies)) },
				"Delete": func() error { return other.Delete(tt.key) },
				"InitiateMultipartUpload": func() error {
					_, err := other.InitiateMultipartUpload(ctx, tt.key, nil)
					return err
				},
			} {
				if err := do(); !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("%s(%q) = %v, want ErrInvalidArgument", call, tt.key, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(tt.key))); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused call made %s (lstat: %v)", tt.key, err)
			}
		})
	}
}

// TestPolicyAlias_DirectoryLeadsToTheRootLater: an object does not become the
// policy file of a store that is open when its policy directory becomes a link
// to the root. No pass acts on it.
func TestPolicyAlias_DirectoryLeadsToTheRootLater(t *testing.T) {
	const key = "logs/a"
	dir := t.TempDir()
	owner := openPolicyStore(t, dir, "policies.json")
	addKept(t, owner, dir)
	other := newMemoryStore(t, dir)
	if err := other.Put("policies.json", strings.NewReader(forgedPolicies)); err != nil {
		t.Fatal(err)
	}
	putOldObject(t, other, key)

	if err := os.Rename(filepath.Join(dir, policyDir), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	makeLink(t, dir, policyDir, ".")
	if got, err := owner.GetPolicies(); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("GetPolicies() = %+v, %v, want ErrInvalidArgument", got, err)
	}
	if err := owner.AddPolicy(common.LifecyclePolicy{ID: "new", Prefix: "x/", Retention: time.Hour, Action: "delete"}); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("AddPolicy() = %v, want ErrInvalidArgument", err)
	}
	owner.processLifecycle(t.Context())
	if _, err := os.Stat(filepath.Join(dir, "logs", "a")); err != nil {
		t.Errorf("the pass acted on the object's bytes: %v", err)
	}
	if now, err := os.ReadFile(filepath.Join(dir, "policies.json")); err != nil || string(now) != forgedPolicies {
		t.Errorf("the object = %q, %v; want it unchanged", now, err)
	}

	if err := os.Remove(filepath.Join(dir, policyDir)); err != nil {
		t.Fatal(err)
	}
	if err := other.Put("policies.json", strings.NewReader("an object")); err != nil {
		t.Errorf("Put() without the link = %v", err)
	}
}

// startUpload uploads the forged policies as the only part of an upload of key.
func startUpload(t *testing.T, l *Local, key string) func() error {
	t.Helper()
	id, err := l.InitiateMultipartUpload(t.Context(), key, nil)
	if err != nil {
		t.Fatal(err)
	}
	part, err := l.UploadPart(t.Context(), key, id, 1, strings.NewReader(forgedPolicies), int64(len(forgedPolicies)))
	if err != nil {
		t.Fatal(err)
	}
	return func() error {
		return l.CompleteMultipartUpload(t.Context(), key, id, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}})
	}
}

// TestPolicyAlias_UploadStartedBeforeTheLink: an upload whose directory became a
// link meanwhile does not end in the policy file.
func TestPolicyAlias_UploadStartedBeforeTheLink(t *testing.T) {
	for name, alias := range policyAliases {
		if alias.link != "alias" {
			continue // the store would be open before its policy directory is a link
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := openPolicyStore(t, dir, alias.setting)
			wantKept := addKept(t, l, dir)
			complete := startUpload(t, l, alias.key)
			makeLink(t, dir, alias.link, alias.target)
			if err := complete(); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("CompleteMultipartUpload() = %v, want ErrInvalidArgument", err)
			}
			wantKept("CompleteMultipartUpload")
		})
	}
}

// TestPolicyAlias_DirectoryReplacedDuringWrite: the directory that counts is the
// one the object is published in, not the one the key led to at first.
func TestPolicyAlias_DirectoryReplacedDuringWrite(t *testing.T) {
	const key = "dir/policies.json"
	for name, write := range map[string]func(t *testing.T, l *Local) func() error{
		"put": func(_ *testing.T, l *Local) func() error {
			return func() error { return l.Put(key, strings.NewReader(forgedPolicies)) }
		},
		"multipart": func(t *testing.T, l *Local) func() error { return startUpload(t, l, key) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := openPolicyStore(t, dir, "policies.json")
			wantKept := addKept(t, l, dir)
			finish := write(t, l)
			l.afterStage = func(string) {
				// The staged files move along, so that the renames find them.
				staged, err := filepath.Glob(filepath.Join(dir, "dir", tmpFilePrefix+"*"))
				if err != nil || len(staged) != 2 {
					t.Errorf("staged files = %v, %v; want two", staged, err)
				}
				for _, file := range staged {
					if err := os.Rename(file, filepath.Join(dir, policyDir, filepath.Base(file))); err != nil {
						t.Error(err)
					}
				}
				if err := os.Remove(filepath.Join(dir, "dir")); err != nil {
					t.Error(err)
				}
				makeLink(t, dir, "dir", policyDir)
			}
			if err := finish(); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("the write = %v, want ErrInvalidArgument", err)
			}
			wantKept("the write")
			left, err := filepath.Glob(filepath.Join(dir, policyDir, tmpFilePrefix+"*"))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range left {
				if !strings.HasSuffix(file, ".lock") {
					t.Errorf("staged file %s is left", file)
				}
			}
		})
	}
}

// TestPolicyAlias_NoDirectoryInThePlaceOfTheFile: a key below the second name of
// a policy file makes no directory where the file belongs.
func TestPolicyAlias_NoDirectoryInThePlaceOfTheFile(t *testing.T) {
	for name, alias := range policyAliases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			makeLink(t, dir, alias.link, alias.target)
			l := openPolicyStore(t, dir, alias.setting)
			if err := l.Put(alias.key+"/x", strings.NewReader("an object")); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("Put(%q) = %v, want ErrInvalidArgument", alias.key+"/x", err)
			}
			mustAddPolicy(t, l, common.LifecyclePolicy{ID: "keep", Prefix: "logs/", Retention: time.Hour, Action: "delete"})
		})
	}
}

// TestPolicyAlias_OrdinaryKeysThroughLinks: a link to a directory of objects,
// and one to the root, still lead to them.
func TestPolicyAlias_OrdinaryKeysThroughLinks(t *testing.T) {
	for _, setting := range []string{"", "conf/policies.json"} {
		for _, target := range []string{".", "real"} {
			t.Run(setting+" "+target, func(t *testing.T) {
				dir := t.TempDir()
				makeLink(t, dir, "alias", target)
				l := openPolicyStore(t, dir, setting)
				wantKept := addKept(t, l, dir)
				for _, key := range []string{"alias/policies.json", "alias/conf/policies.json", "alias/new/deep/object"} {
					if err := l.Put(key, strings.NewReader("one")); err != nil {
						t.Fatalf("Put(%q) = %v", key, err)
					}
					wantContent(t, l, strings.Replace(key, "alias", target, 1), "one")
					if err := l.UpdateMetadata(t.Context(), key, &common.Metadata{ContentType: "text/plain"}); err != nil {
						t.Errorf("UpdateMetadata(%q) = %v", key, err)
					}
					if err := startUpload(t, l, key)(); err != nil {
						t.Errorf("CompleteMultipartUpload(%q) = %v", key, err)
					}
					wantContent(t, l, key, forgedPolicies)
				}
				if err := l.Delete("alias/policies.json"); err != nil {
					t.Errorf("Delete() = %v", err)
				}
				wantKept("the calls on ordinary keys")
			})
		}
	}
}
