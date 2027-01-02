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

//go:build local && unix

package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestPolicyLink_ReadsRefused: a key whose last part is a link to a policy file
// reads nothing of it, in the store that has the policies and in one with other
// settings.
func TestPolicyLink_ReadsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		setting string
		links   [][2]string // name and target
	}{
		"default file":    {"", [][2]string{{"logs/a", "../.lifecycle-policies.json"}}},
		"custom file":     {"conf/policies.json", [][2]string{{"logs/a", "../.tmp-lifecycle/conf/policies.json"}}},
		"link to a link":  {"", [][2]string{{"logs/b", "../.lifecycle-policies.json"}, {"logs/a", "b"}}},
		"through a link":  {"", [][2]string{{"logs/up", ".."}, {"logs/a", "up/.lifecycle-policies.json"}}},
		"file of no one":  {"", [][2]string{{"logs/a", "../.replication-policies.json"}}},
		"link to nowhere": {"conf/policies.json", [][2]string{{"logs/a", "../.lifecycle-policies.json"}}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			owner := openPolicyStore(t, dir, tc.setting)
			wantKept := addKept(t, owner, dir)
			if name == "file of no one" {
				if err := os.WriteFile(filepath.Join(dir, common.ReplicationPolicyFile), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(dir, "logs"), 0750); err != nil {
				t.Fatal(err)
			}
			for _, link := range tc.links {
				if err := os.Symlink(link[1], filepath.Join(dir, link[0])); err != nil {
					t.Fatal(err)
				}
			}
			for who, l := range map[string]*Local{"owner": owner, "other settings": newMemoryStore(t, dir)} {
				destination := &archiveStore{}
				for call, do := range map[string]func() error{
					"Get": func() error {
						reader, err := l.Get("logs/a")
						if err == nil {
							_ = reader.Close()
						}
						return err
					},
					"GetMetadata": func() error { _, err := l.GetMetadata(t.Context(), "logs/a"); return err },
					"Exists":      func() error { _, err := l.Exists(t.Context(), "logs/a"); return err },
					"Archive":     func() error { return l.Archive("logs/a", destination) },
				} {
					err := do()
					if name == "link to nowhere" && (call == "Get" || call == "Archive") {
						if !errors.Is(err, common.ErrKeyNotFound) {
							t.Errorf("%s, %s() = %v, want ErrKeyNotFound", who, call, err)
						}
						continue
					}
					if !errors.Is(err, common.ErrInvalidArgument) {
						t.Errorf("%s, %s() = %v, want ErrInvalidArgument", who, call, err)
					}
				}
				if len(destination.puts) != 0 {
					t.Errorf("%s: archived %q, want nothing", who, destination.puts)
				}
			}
			wantKept("the reads")
			if err := owner.Delete("logs/a"); err != nil && !errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("Delete of the link = %v", err)
			}
			wantKept("the removal of the link")
		})
	}
}

// TestPolicyLink_OrdinaryLinksAreRead: a link to another object of the store
// reads that object.
func TestPolicyLink_OrdinaryLinksAreRead(t *testing.T) {
	dir := t.TempDir()
	l := newMemoryStore(t, dir)
	if err := l.Put("real/a", strings.NewReader("one")); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{{"real/b", "a"}, {"c", "real/b"}} {
		if err := os.Symlink(link[1], filepath.Join(dir, link[0])); err != nil {
			t.Fatal(err)
		}
		wantContent(t, l, link[0], "one")
		if there, err := l.Exists(t.Context(), link[0]); err != nil || !there {
			t.Errorf("Exists(%q) = %v, %v; want true", link[0], there, err)
		}
	}
}

// TestPolicyLink_ReadsDuringWrites: a reader gets one of the contents while the
// object is replaced again and again.
func TestPolicyLink_ReadsDuringWrites(t *testing.T) {
	l := newMemoryStore(t, t.TempDir())
	if err := l.Put("a", strings.NewReader("one")); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		var err error
		for range 200 {
			err = errors.Join(err, l.Put("a", strings.NewReader("one")))
		}
		written <- err
	}()
	for {
		select {
		case err := <-written:
			if err != nil {
				t.Error(err)
			}
			return
		default:
			wantContent(t, l, "a", "one")
		}
	}
}
