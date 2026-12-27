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

package surface

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// TestUpgradeData fails when the upgrade test has no data of the previous
// release, although the freeze requires it.
func TestUpgradeData(t *testing.T) {
	released := func(version string) (bool, error) { return ReleasedBefore("../..", version) }
	if err := CheckUpgradeData(os.DirFS("../.."), released); err != nil {
		t.Error(err)
	}
	if err := CheckUpgradeUnchanged("../.."); err != nil {
		t.Error(err)
	}
}

func TestCheckUpgradeData(t *testing.T) {
	const unreleased = "# Changelog\n\n## [Unreleased]\n\n"
	file := func(text string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(text)} }
	for _, tc := range []struct {
		name, version, changelog, data string
		// want is the text of the error. Empty means there is none.
		want string
	}{
		{"alpha", "0.9.0-alpha", "## [0.9.0-alpha] - d\n## [0.8.0-alpha] - d\n", "", ""},
		{"first frozen version, no data", "1.0.0-rc.1", "## [1.0.0-rc.1] - d\n## [1.0.0-alpha] - d\n", "", "release 1.0.0-alpha"},
		{"first frozen version, data", "1.0.0-rc.1", "## [1.0.0-rc.1] - d\n## [1.0.0-alpha] - d\n", "1.0.0-alpha", ""},
		{"alpha after an alpha", "1.0.0-alpha.2", "## [1.0.0-alpha] - d\n", "", ""},
		{"frozen, no data", "1.0.0", "## [1.0.0] - d\n## [1.0.0-rc.1] - d\n", "", "release 1.0.0-rc.1"},
		{"frozen, data of another release", "1.1.0", "## [1.1.0] - d\n## [1.0.1] - d\n## [1.0.0] - d\n", "1.0.0", "release 1.0.1"},
		{"frozen, data", "1.1.0", "## [1.1.0] - d\n## [1.0.1] - d\n", "1.0.1", ""},
		{"alpha after a release", "1.1.0-alpha", "## [1.0.0] - d\n", "", "release 1.0.0"},
		{"version has no heading yet", "1.0.1", "## [1.0.0] - d\n", "", "release 1.0.0"},
		{"released, no data of the version", "1.0.0", "## [1.0.0] - d\n## [1.0.0-rc.1] - d\n", "1.0.0-rc.1", "release 1.0.0,"},
		{"released, data of the version", "1.0.0", "## [1.0.0] - d\n", "1.0.0", ""},
		{"next major", "2.0.0", "## [2.0.0] - d\n## [1.4.0] - d\n", "", ""},
		{"no earlier release", "1.0.0", "", "", ""},
		{"malformed heading", "1.0.1", "## [1.0] - d\n", "", changelogFile},
		{"malformed version", "1.0", "", "", versionFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{versionFile: file(tc.version + "\n"), changelogFile: file(unreleased + tc.changelog)}
			if tc.data != "" {
				fsys[UpgradeDir+"/"+tc.data+"/upgrade/empty"] = file("")
			}
			err := CheckUpgradeData(fsys, func(string) (bool, error) { return strings.HasPrefix(tc.name, "released"), nil })
			if tc.want != "" {
				wantErr(t, err, tc.want)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
	wantErr(t, CheckUpgradeData(fstest.MapFS{versionFile: file("1.0.0")}, nil), changelogFile)
	wantErr(t, CheckUpgradeData(fstest.MapFS{}, nil), versionFile)
	fsys := fstest.MapFS{versionFile: file("1.0.0"), changelogFile: file("## [1.0.0] - d\n")}
	wantErr(t, CheckUpgradeData(fsys, func(string) (bool, error) { return false, errNoTags }), errNoTags.Error())
}

func TestReleasedBefore(t *testing.T) {
	root := guardTree(t, "1.0.0", GoAPIFile, []byte("m/p.Run func()\n"))
	_, err := ReleasedBefore(root, "1.0.0")
	wantErr(t, err, errNoTags.Error())
	run := func(args ...string) {
		t.Helper()
		if _, err := git(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	released := func(version string, want bool) {
		t.Helper()
		got, err := ReleasedBefore(root, version)
		if err != nil || got != want {
			t.Errorf("ReleasedBefore(%s) = %v, %v, want %v", version, got, err, want)
		}
	}
	run("tag", "v1.0.0")
	released("1.0.0", false) // the release commit
	released("1.0.1", false)
	writeFile(t, filepath.Join(root, "later"), "")
	commitAll(t, root, false)
	released("1.0.0", true)
	_, err = ReleasedBefore(filepath.Join(root, "no-such-directory"), "1.0.0")
	wantErr(t, err, "list the release tags")
}

// TestCheckUpgradeUnchanged changes the recorded data in the working tree, as
// a pull request does that changes the reader together with it.
func TestCheckUpgradeUnchanged(t *testing.T) {
	old := UpgradeDir + "/1.0.0/upgrade/object"
	for _, tc := range []struct {
		name, version, file, content, want string
	}{
		{"same", "1.0.0", "", "", ""},
		{"changed", "1.0.0", old, "new", "object of a release must stay"},
		{"removed", "1.0.0", old, "", "object of a release must stay"},
		{"added to a release", "1.0.0", old + ".metadata.json", "{}", "was added"},
		{"a new release", "1.0.0", UpgradeDir + "/1.1.0/upgrade/object", "new", ""},
		{"changed before the freeze", "1.0.0-alpha", old, "new", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := guardTree(t, tc.version, GoAPIFile, nil)
			write := func(file, content string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(root, file), content)
			}
			write(old, "old")
			commitAll(t, root, true)
			switch {
			case tc.name == "removed":
				if err := os.Remove(filepath.Join(root, tc.file)); err != nil {
					t.Fatal(err)
				}
			case tc.file != "":
				write(tc.file, tc.content)
			}
			err := CheckUpgradeUnchanged(root)
			if tc.want != "" {
				wantErr(t, err, tc.want)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}

// TestUpgradeDataTarget proves that `make upgrade-data` passes FROM on as it
// is: neither make nor the shell runs what is in it.
func TestUpgradeDataTarget(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not installed")
	}
	dir := t.TempDir()
	mark, record := filepath.Join(dir, "mark"), filepath.Join(dir, "record")
	// This go command only records its last argument.
	writeFile(t, filepath.Join(dir, "bin", "go"), "#!/bin/sh\nfor last; do :; done\nprintf %s \"$last\" > '"+record+"'\n")
	if err := os.Chmod(filepath.Join(dir, "bin", "go"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains([]string{"MAKEFLAGS", "MFLAGS", "MAKELEVEL", "FROM", "PATH"}, name)
	})
	env = append(env, "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, from := range []string{
		"v1.0.0",
		"$(shell touch " + mark + ")",
		"'; touch " + mark + "; '",
		`"; touch ` + mark + `; "`,
		"`touch " + mark + "`",
		"$$(touch " + mark + ")",
	} {
		for _, place := range []string{"argument", "environment"} {
			t.Run(place+" "+from, func(t *testing.T) {
				cmd := exec.CommandContext(t.Context(), "make", "-C", "../..", "upgrade-data")
				cmd.Env = env
				if place == "argument" {
					cmd.Args = append(cmd.Args, "FROM="+from)
				} else {
					cmd.Env = append(slices.Clone(env), "FROM="+from)
				}
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("%v\n%s", err, out)
				}
				if got, want := readFile(t, record), "-upgrade-from="+from; got != want {
					t.Errorf("the test gets %q, want %q", got, want)
				}
				if _, err := os.Stat(mark); err == nil {
					t.Error("a command in FROM ran")
					if err := os.Remove(mark); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}

	cmd := exec.CommandContext(t.Context(), "make", "-C", "../..", "upgrade-data")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "FROM is missing") {
		t.Errorf("without FROM: %v\n%s", err, out)
	}
}
