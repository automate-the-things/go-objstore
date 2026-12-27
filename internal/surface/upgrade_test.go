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
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestUpgradeData fails when the upgrade test has no data of the previous
// release, although the freeze requires it.
func TestUpgradeData(t *testing.T) {
	if err := CheckUpgradeData("../.."); err != nil {
		t.Error(err)
	}
	if err := CheckUpgradeUnchanged("../.."); err != nil {
		t.Error(err)
	}
}

// release commits the tree at root and gives the commit a tag.
func release(t *testing.T, root, tag string) {
	t.Helper()
	commitAll(t, root, false)
	if _, err := git(root, "tag", tag); err != nil {
		t.Fatal(err)
	}
}

// TestCheckUpgradeData makes a repository with one commit for each tag. Its
// change log names other releases, which decide nothing.
func TestCheckUpgradeData(t *testing.T) {
	const changelog = "# Changelog\n\n```\n## [9.9.9]\n```\n\n## [0.1.0]\n"
	const noTag, incomplete = "the repository has no release tag", "the release tags are incomplete"
	for _, tc := range []struct {
		name, version string
		tags          []string
		// data is the release that has a data directory, and want the text of
		// the error. Empty means there is none.
		data, want string
	}{
		{"alpha", "0.9.0-alpha", nil, "", ""},
		{"alpha after an alpha", "1.0.0-alpha.2", []string{"v1.0.0-alpha"}, "", ""},
		{"first frozen version, no data", "1.0.0-rc.1", []string{"v1.0.0-alpha"}, "", "release 1.0.0-alpha"},
		{"first frozen version, data", "1.0.0-rc.1", []string{"v1.0.0-alpha"}, "1.0.0-alpha", ""},
		{"frozen, no data", "1.0.0", []string{"v1.0.0-rc.1"}, "", "release 1.0.0-rc.1"},
		{"frozen, data of another release", "1.1.0", []string{"v1.0.0", "v1.0.1"}, "1.0.0", "release 1.0.1"},
		{"frozen, data", "1.1.0", []string{"v1.0.0", "v1.0.1"}, "1.0.1", ""},
		{"alpha after a release", "1.1.0-alpha", []string{"v1.0.0"}, "", "release 1.0.0"},
		{"release after its candidates", "1.0.1", []string{"v1.0.0-rc.1", "v1.0.0"}, "1.0.0-rc.1", "release 1.0.0,"},
		{"tenth candidate", "1.0.0", []string{"v1.0.0-rc.10", "v1.0.0-rc.9"}, "1.0.0-rc.9", "release 1.0.0-rc.10,"},
		{"released, no data of the version", "1.0.0", []string{"v1.0.0-rc.1", "v1.0.0"}, "1.0.0-rc.1", "release 1.0.0,"},
		{"released, data of the version", "1.0.0", []string{"v1.0.0"}, "1.0.0", ""},
		{"next major", "2.0.0", []string{"v1.4.0"}, "", ""},
		{"next major released too", "1.4.1", []string{"v1.4.0", "v2.0.0-alpha"}, "", "release 1.4.0"},
		{"tags of other modules", "1.1.0", []string{"v1.0.0", "backup/v1.0.5", "api/sdks/go/v1.0.6", "pre-v1.0.7"}, "", "release 1.0.0,"},
		{"tags of other modules only", "1.0.0", []string{"backup/v1.0.0-rc.1", "v1", "vendor/v1.0.0"}, "", noTag},
		{"no tags", "1.0.0", nil, "", noTag},
		{"no tag of the major version", "1.0.1", []string{"v0.9.2-alpha"}, "", incomplete},
		{"first version of the major", "1.0.0", []string{"v0.9.2-alpha"}, "", ""},
		{"malformed version", "1.0", nil, "", versionFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "CHANGELOG.md"), changelog)
			writeFile(t, filepath.Join(root, versionFile), tc.version+"\n")
			for _, tag := range tc.tags {
				release(t, root, tag)
			}
			if tc.data != "" {
				writeFile(t, filepath.Join(root, UpgradeDir, tc.data, "object"), "old")
			}
			commitAll(t, root, false)
			err := CheckUpgradeData(root)
			if tc.want != "" {
				wantErr(t, err, tc.want)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
	wantErr(t, CheckUpgradeData(t.TempDir()), versionFile)
}

// TestUpgradeDataIsServed has data that the conformance suite does not serve
// under the name of the release.
func TestUpgradeDataIsServed(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(root, dir string) error
	}{
		{"link to older data", func(_, dir string) error { return os.Symlink("1.0.0-rc.1", dir) }},
		{"link to a directory elsewhere", func(root, dir string) error { return os.Symlink(root, dir) }},
		{"file", func(_, dir string) error { return os.WriteFile(dir, []byte("old"), 0o600) }},
		{"empty directory", func(_, dir string) error { return os.Mkdir(dir, 0o750) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := guardTree(t, "1.1.0", GoAPIFile, nil)
			release(t, root, "v1.0.0")
			writeFile(t, filepath.Join(root, UpgradeDir, "1.0.0-rc.1", "object"), "old")
			if err := tc.make(root, filepath.Join(root, UpgradeDir, "1.0.0")); err != nil {
				t.Fatal(err)
			}
			wantErr(t, CheckUpgradeData(root), "release 1.0.0,")
		})
	}
}

// TestUpgradeDataHistory proves that the check does not pass because the clone
// lacks history, and that it leaves out a release that HEAD does not contain.
func TestUpgradeDataHistory(t *testing.T) {
	root := guardTree(t, "1.1.0", GoAPIFile, nil)
	writeFile(t, filepath.Join(root, UpgradeDir, "1.0.0", "object"), "old")
	release(t, root, "v1.0.0")
	commitAll(t, root, true)
	if err := CheckUpgradeData(root); err != nil {
		t.Fatal(err)
	}

	clone := filepath.Join(t.TempDir(), "clone")
	if _, err := git(root, "clone", "--quiet", "--depth=1", "file://"+root, clone); err != nil {
		t.Fatal(err)
	}
	wantErr(t, CheckUpgradeData(clone), "fetch-depth: 0")
	if _, err := git(clone, "fetch", "--quiet", "--depth=1", "--tags", "origin"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, CheckUpgradeData(clone), "in a shallow clone")

	if _, err := git(root, "checkout", "--quiet", "-b", "other"); err != nil {
		t.Fatal(err)
	}
	release(t, root, "v1.0.1")
	wantErr(t, CheckUpgradeData(root), "release 1.0.1,")
	if _, err := git(root, "checkout", "--quiet", "-"); err != nil {
		t.Fatal(err)
	}
	if err := CheckUpgradeData(root); err != nil {
		t.Errorf("a release on another branch: %v", err)
	}

	if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	wantErr(t, CheckUpgradeData(root), "list the release tags")
}

// TestReleaseRestoreCommit follows the release target: the tagged commit has no
// in-repo replace, and the next commit puts it back. Both are pushed at once,
// before anyone can record the data of the release.
func TestReleaseRestoreCommit(t *testing.T) {
	const subject = "chore(release): restore in-repo replaces after v1.0.0"
	const released, dropped = "module m/backup\n\nreplace m => ../\n", "module m/backup\n"
	for _, tc := range []struct {
		name, subject, file string
		// again adds one more commit.
		again, want bool
	}{
		{"restore commit", subject, "backup/go.mod", false, false},
		{"commit after the restore commit", subject, "backup/go.mod", true, true},
		{"restore commit of another release", subject + "1", "backup/go.mod", false, true},
		{"another subject", "build: change a replace", "backup/go.mod", false, true},
		{"another file", subject, "backup/code.go", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := guardTree(t, "1.0.0", GoAPIFile, []byte("m/p.Run func()\n"))
			commit := func(file, content, subject string) {
				t.Helper()
				writeFile(t, filepath.Join(root, file), content)
				commitAll(t, root, false)
				if _, err := git(root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false",
					"-c", "core.hooksPath=/dev/null", "commit", "--amend", "--quiet", "-m", subject); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, filepath.Join(root, UpgradeDir, "1.0.0-rc.1", "object"), "old")
			release(t, root, "v1.0.0-rc.1")
			commit("backup/go.mod", dropped, "chore(release): v1.0.0")
			if _, err := git(root, "tag", "v1.0.0"); err != nil {
				t.Fatal(err)
			}
			commit(tc.file, released, tc.subject)
			if tc.again {
				commit("backup/go.mod", dropped, subject)
			}
			got, err := developmentAfter(root, "1.0.0")
			if err != nil || got != tc.want {
				t.Errorf("developmentAfter = %v, %v, want %v", got, err, tc.want)
			}
			err = CheckUpgradeData(root)
			if tc.want {
				wantErr(t, err, "release 1.0.0,")
			} else if err != nil {
				t.Errorf("the push of the release needs data: %v", err)
			}
		})
	}
}

// TestStoredDirs fails when the list of surfaces names a directory of stored
// objects that CheckUpgradeUnchanged does not watch.
func TestStoredDirs(t *testing.T) {
	list, err := Load(os.DirFS("../.."), ListFile)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, e := range list.Surfaces {
		if e.Kind == "stored-form" && e.Baseline != "" {
			want = append(want, e.Baseline)
		}
	}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(storedDirs)); !slices.Equal(got, slices.Compact(want)) {
		t.Errorf("the guard watches %v, the list names %v", got, want)
	}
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
		{"changed encrypted object", "1.0.0", storedDirs[0] + "/store/object", "new", "object of a release must stay"},
		{"changed changelog", "1.0.0", storedDirs[1] + "/store/object", "new", "object of a release must stay"},
		{"changed backup repository", "1.0.0", storedDirs[2] + "/store/object", "new", "object of a release must stay"},
		{"removed", "1.0.0", storedDirs[2] + "/store/object", "", "object of a release must stay"},
		{"added to a stored form", "1.0.0", storedDirs[2] + "/store/other", "new", "was added"},
		{"stored form of a new release", "1.0.0", storedDirs[2] + "/1.1.0/object", "new", ""},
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
			for _, dir := range storedDirs {
				write(dir+"/store/object", "old")
			}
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

// TestCheckUpgradeUnchangedLinks puts a link to equal data in place of the
// recorded data, or of a directory above or below it.
func TestCheckUpgradeUnchangedLinks(t *testing.T) {
	release := UpgradeDir + "/1.0.0"
	for _, linked := range []string{
		path.Dir(UpgradeDir), UpgradeDir, release, release + "/upgrade", release + "/upgrade/object", release + ".commit",
		storedDirs[0], storedDirs[1] + "/store", storedDirs[2] + "/store/object",
	} {
		t.Run(linked, func(t *testing.T) {
			root := guardTree(t, "1.0.0", GoAPIFile, nil)
			files := []string{release + "/upgrade/object", release + ".commit"}
			for _, dir := range storedDirs {
				files = append(files, dir+"/store/object")
			}
			for _, file := range files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(root, file), "old")
			}
			commitAll(t, root, true)
			if err := CheckUpgradeUnchanged(root); err != nil {
				t.Fatalf("without a link: %v", err)
			}
			data := filepath.Join(t.TempDir(), "data")
			if err := os.Rename(filepath.Join(root, linked), data); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(data, filepath.Join(root, linked)); err != nil {
				t.Fatal(err)
			}
			wantErr(t, CheckUpgradeUnchanged(root), linked+" is a link")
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
