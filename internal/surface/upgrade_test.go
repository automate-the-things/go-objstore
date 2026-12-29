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
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/tools/go/packages"
)

// TestUpgradeData fails when the upgrade test has no complete data of the
// previous release, although the freeze requires it, and when recorded data
// names another commit than its release tag.
func TestUpgradeData(t *testing.T) {
	t.Parallel()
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
	runGit(t, root, "tag", tag)
}

// recordUpgrade writes the complete data of the release, whose tag the
// repository at root has.
func recordUpgrade(t *testing.T, root, release string) {
	t.Helper()
	dir := filepath.Join(root, UpgradeDir, release)
	for _, file := range upgradeFiles {
		writeFile(t, filepath.Join(dir, file), "old")
	}
	tag := "v" + release
	commit, err := git(root, "rev-parse", "--verify", tag+"^{commit}")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir+".commit", tag+" "+string(commit))
}

// releaseFiles names, for each recorded release, the files that it wrote beside
// upgradeFiles. A later release can write more files, and the data of an earlier
// one stays as it is: a new release gets an entry of its own.
var releaseFiles = map[string][]string{
	"0.9.2-alpha": nil,
}

var errInventory = errors.New("the recorded files are not those of the release")

// regularFiles returns the sorted names of the files below dir. It opens none
// of them, and refuses a link and a special file by its directory entry.
func regularFiles(dir string) ([]string, error) {
	var files []string
	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%s %w", name, errLinked)
		}
		files = append(files, name)
		return nil
	})
	slices.Sort(files)
	return files, err
}

// checkInventory compares the data directory of each release under dir with its
// entry in extra.
func checkInventory(dir string, extra map[string][]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	missing := maps.Clone(extra)
	for _, e := range entries {
		if !e.IsDir() {
			if !e.Type().IsRegular() {
				errs = append(errs, fmt.Errorf("%w: %s %w", errInventory, e.Name(), errLinked))
			}
			continue
		}
		more, ok := extra[e.Name()]
		if !ok {
			errs = append(errs, fmt.Errorf("%w: %s has no entry in releaseFiles", errInventory, e.Name()))
			continue
		}
		delete(missing, e.Name())
		got, err := regularFiles(filepath.Join(dir, e.Name()))
		if err != nil {
			errs = append(errs, fmt.Errorf("%w: %s: %w", errInventory, e.Name(), err))
			continue
		}
		want := slices.Sorted(slices.Values(slices.Concat(upgradeFiles, more)))
		if !slices.Equal(got, want) {
			errs = append(errs, fmt.Errorf("%w: %s has %q, want %q", errInventory, e.Name(), got, want))
		}
	}
	for _, release := range slices.Sorted(maps.Keys(missing)) {
		errs = append(errs, fmt.Errorf("%w: %s has no data directory", errInventory, release))
	}
	return errors.Join(errs...)
}

// TestUpgradeFiles fails when a data directory does not hold what its release
// wrote. The conformance suite reads the objects in the same directories.
func TestUpgradeFiles(t *testing.T) {
	t.Parallel()
	if err := checkInventory(filepath.Join("../..", UpgradeDir), releaseFiles); err != nil {
		t.Error(err)
	}
}

// TestUpgradeFilesOfEachRelease has a release that wrote a file more than the
// one before it.
func TestUpgradeFilesOfEachRelease(t *testing.T) {
	t.Parallel()
	const sidecar = "upgrade/empty.checksum"
	both := map[string][]string{"1.0.0": nil, "1.1.0": {sidecar}}
	for _, tc := range []struct {
		name  string
		extra map[string][]string
		// change is the file that is written, or removed when it exists.
		change string
		// want is a text of the error. Empty means there is none.
		want string
	}{
		{"a file more in the later release", both, "", ""},
		{"later release without its new file", both, "1.1.0/" + sidecar, "1.1.0 has"},
		{"new file in the earlier release", both, "1.0.0/" + sidecar, "1.0.0 has"},
		{"earlier release without a file", both, "1.0.0/upgrade/empty", "1.0.0 has"},
		{"release without an entry", map[string][]string{"1.0.0": nil}, "", "1.1.0 has no entry"},
		{"entry without a release", map[string][]string{"1.0.0": nil, "1.1.0": {sidecar}, "1.2.0": nil}, "", "1.2.0 has no data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for release, more := range both {
				for _, file := range slices.Concat(upgradeFiles, more) {
					writeFile(t, filepath.Join(dir, release, file), "old")
				}
			}
			if tc.change != "" {
				file := filepath.Join(dir, tc.change)
				if err := os.Remove(file); errors.Is(err, os.ErrNotExist) {
					writeFile(t, file, "new")
				} else if err != nil {
					t.Fatal(err)
				}
			}
			err := checkInventory(dir, tc.extra)
			if tc.want != "" {
				wantErr(t, err, tc.want)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}

// TestUpgradeFilesOpensNothing puts a link where a release has a file or a
// directory. TestUpgradeFilesPipes does the same with a pipe.
func TestUpgradeFilesOpensNothing(t *testing.T) {
	t.Parallel()
	link := func(target string) func(string) error {
		return func(name string) error { return os.Symlink(target, name) }
	}
	for _, tc := range []struct {
		name, file string
		make       func(name string) error
	}{
		{"link to a file of the release", "1.0.0/upgrade/empty", link("by/rest")},
		{"link to nothing", "1.0.0/upgrade/empty", link("gone")},
		{"link to a directory", "1.0.0/upgrade/by", link("../../other/upgrade/by")},
		{"release that is a link", "1.1.0", link("1.0.0")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantInventoryRefused(t, tc.file, tc.make)
		})
	}
}

// wantInventoryRefused calls replace for the path of file in the data of the
// releases, and wants an inventory that refuses what is there without a wait.
func wantInventoryRefused(t *testing.T, file string, replace func(name string) error) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "releases")
	for _, name := range upgradeFiles {
		writeFile(t, filepath.Join(dir, "1.0.0", name), "old")
		writeFile(t, filepath.Join(root, "other", name), "old")
	}
	extra := map[string][]string{"1.0.0": nil}
	if err := checkInventory(dir, extra); err != nil {
		t.Fatalf("before the change: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dir, file)); err != nil {
		t.Fatal(err)
	}
	if err := replace(filepath.Join(dir, file)); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- checkInventory(dir, extra) }()
	select {
	case err := <-result:
		wantErr(t, err, path.Base(file)+" is a link")
	case <-time.After(10 * time.Second):
		t.Fatal("the inventory waits for a file that it opened")
	}
}

// TestSuiteOnWindows type-checks the tests of this package for Windows. Go
// compiles all of them before it runs one, so a call that Windows does not have
// belongs in a file with a build constraint.
func TestSuiteOnWindows(t *testing.T) {
	t.Parallel()
	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedDeps | packages.NeedModule | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo,
		Env:   append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0", "GOPACKAGESDRIVER=off"),
		Tests: true,
	}, ".")
	if err != nil {
		t.Fatal(err)
	}
	read := false
	for _, pkg := range pkgs {
		for _, err := range pkg.Errors {
			t.Error(err)
		}
		for _, file := range pkg.CompiledGoFiles {
			read = read || filepath.Base(file) == "upgrade_test.go"
		}
	}
	if !read {
		t.Error("the tests are not among the files")
	}
}

// TestUpgradeDataComplete has a data directory that lacks a part of what the
// release wrote. Once the main branch has it, the part cannot be added.
func TestUpgradeDataComplete(t *testing.T) {
	t.Parallel()
	const dir = UpgradeDir + "/1.0.0"
	remove := func(names ...string) func(root string) error {
		return func(root string) error {
			var errs []error
			for _, name := range names {
				errs = append(errs, os.RemoveAll(filepath.Join(root, name)))
			}
			return errors.Join(errs...)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(root string) error
		// want are texts of the error. Empty means there is none.
		want []string
	}{
		{"complete", remove(), nil},
		{"only a README", func(root string) error {
			if err := remove(dir, dir+".commit")(root); err != nil {
				return err
			}
			if err := os.Mkdir(filepath.Join(root, dir), 0o750); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(root, dir, "README.md"), []byte("later"), 0o600)
		}, append([]string{"1.0.0.commit"}, upgradeFiles...)},
		{"no record", remove(dir + ".commit"), []string{"1.0.0.commit"}},
		{"no object", remove(dir + "/upgrade/empty"), []string{"upgrade/empty:"}},
		{"no metadata", remove(dir + "/upgrade/by/quic.metadata.json"), []string{"upgrade/by/quic.metadata.json:"}},
		{"no replication policy", remove(dir + "/.replication-policies.json"), []string{".replication-policies.json:"}},
		{"linked object", func(root string) error {
			if err := remove(dir + "/upgrade/empty")(root); err != nil {
				return err
			}
			return os.Symlink("by/rest", filepath.Join(root, dir, "upgrade/empty"))
		}, []string{"upgrade/empty is a link"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := treeOnce(t, "release with data", func(root string) {
				writeFile(t, filepath.Join(root, versionFile), "1.1.0\n")
				release(t, root, "v1.0.0")
				recordUpgrade(t, root, "1.0.0")
			})
			if err := tc.change(root); err != nil {
				t.Fatal(err)
			}
			err := CheckUpgradeData(root)
			if len(tc.want) == 0 && err != nil {
				t.Error(err)
			}
			for _, want := range tc.want {
				wantErr(t, err, dir+" is not complete")
				wantErr(t, err, want)
			}
		})
	}
}

// TestUpgradeDataRecord has a .commit file that does not name the commit of the
// release tag. The freeze makes it permanent, so an alpha is checked too.
func TestUpgradeDataRecord(t *testing.T) {
	const file = UpgradeDir + "/0.9.2-alpha.commit"
	const another, missing = "names another commit than the release tag", "the release tags are incomplete"
	const form = "does not hold the tag and the commit"
	const alone = file + " has no data directory"
	wrong := strings.Repeat("0123456789", 4)
	for _, tc := range []struct {
		name string
		// record is the content of the file. Empty means the right one.
		record string
		// destroy names the thing to remove from the repository.
		destroy string
		// local and ci are texts of the error. Empty means there is none.
		local, ci string
	}{
		{"right commit", "", "", "", ""},
		{"wrong commit", "v0.9.2-alpha " + wrong + "\n", "", another, another},
		{"tag object", "v0.9.2-alpha TAG\n", "", another, another},
		{"another tag", "v0.9.1-alpha " + wrong + "\n", "", form, form},
		{"short id", "v0.9.2-alpha " + wrong[:12] + "\n", "", form, form},
		{"no tag in the clone", "", "tag", "", missing},
		{"no tag in the clone, short id", "v0.9.2-alpha " + wrong[:12] + "\n", "tag", form, form},
		{"source archive", "", "repository", "", ""},
		{"no record", "", "record", file, file},
		{"record without data", "", "data", alone, alone},
		{"record with an empty directory", "", "files", alone, alone},
		{"record with a file for its data", "", "directory", alone, alone},
	} {
		for ci, want := range map[string]string{"": tc.local, "true": tc.ci} {
			t.Run(tc.name+", CI="+ci, func(t *testing.T) {
				t.Setenv("CI", ci)
				root := treeOnce(t, "alpha with data", func(root string) {
					writeFile(t, filepath.Join(root, versionFile), "0.9.0-alpha\n")
					commitAll(t, root, false)
					runGit(t, root, "tag", "--annotate", "--message=t", "v0.9.2-alpha")
					recordUpgrade(t, root, "0.9.2-alpha")
				})
				if tc.record != "" {
					tag, err := git(root, "rev-parse", "refs/tags/v0.9.2-alpha")
					if err != nil {
						t.Fatal(err)
					}
					record := strings.Replace(tc.record, "TAG", strings.TrimSpace(string(tag)), 1)
					writeFile(t, filepath.Join(root, file), record)
				}
				var err error
				switch tc.destroy {
				case "tag":
					_, err = git(root, "tag", "--delete", "v0.9.2-alpha")
				case "repository":
					err = os.RemoveAll(filepath.Join(root, ".git"))
				case "record":
					err = os.Remove(filepath.Join(root, file))
				case "data", "files", "directory":
					data := filepath.Join(root, UpgradeDir, "0.9.2-alpha")
					err = os.RemoveAll(data)
					if tc.destroy == "files" {
						err = errors.Join(err, os.Mkdir(data, 0o750))
					}
					if tc.destroy == "directory" {
						writeFile(t, data, "")
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				err = CheckUpgradeData(root)
				if want != "" {
					wantErr(t, err, want)
				} else if err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// TestCheckUpgradeData makes a repository with one commit for each tag. Its
// change log names other releases, which decide nothing.
func TestCheckUpgradeData(t *testing.T) {
	t.Parallel()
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
		{"candidates without a dot, data of the earlier", "1.0.0", []string{"v1.0.0-rc2", "v1.0.0-rc10"}, "1.0.0-rc10", "release 1.0.0-rc2,"},
		{"candidates without a dot, data of the latest", "1.0.0", []string{"v1.0.0-rc2", "v1.0.0-rc10"}, "1.0.0-rc2", ""},
		{"released, no data of the version", "1.0.0", []string{"v1.0.0-rc.1", "v1.0.0"}, "1.0.0-rc.1", "release 1.0.0,"},
		{"released, data of the version", "1.0.0", []string{"v1.0.0"}, "1.0.0", ""},
		{"next major, no data", "2.0.0", []string{"v1.3.0", "v1.4.0"}, "1.3.0", "release 1.4.0,"},
		{"next major, data", "2.0.0", []string{"v1.3.0", "v1.4.0"}, "1.4.0", ""},
		{"next major released, no data of the last", "2.0.0-rc.1", []string{"v1.4.0", "v2.0.0-rc.1"}, "1.4.0", "release 2.0.0-rc.1,"},
		{"alpha of the next major", "2.0.0-alpha", []string{"v1.4.0"}, "", ""},
		{"only a later major", "1.0.0", []string{"v2.0.0-alpha"}, "", ""},
		{"next major released too", "1.4.1", []string{"v1.4.0", "v2.0.0-alpha"}, "", "release 1.4.0"},
		{"tags of other modules", "1.1.0", []string{"v1.0.0", "backup/v1.0.5", "api/sdks/go/v1.0.6", "pre-v1.0.7"}, "", "release 1.0.0,"},
		{"tags of other modules only", "1.0.0", []string{"backup/v1.0.0-rc.1", "v1", "vendor/v1.0.0"}, "", noTag},
		{"no tags", "1.0.0", nil, "", noTag},
		{"no tag of the major version", "1.0.1", []string{"v0.9.2-alpha"}, "", incomplete},
		{"first candidate of the major, no data", "1.0.0-rc.1", []string{"v0.9.2-alpha"}, "", "release 0.9.2-alpha,"},
		{"first candidate of the major, data", "1.0.0-rc.1", []string{"v0.9.2-alpha"}, "0.9.2-alpha", ""},
		{"malformed version", "1.0", nil, "", versionFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "CHANGELOG.md"), changelog)
			writeFile(t, filepath.Join(root, versionFile), tc.version+"\n")
			for _, tag := range tc.tags {
				release(t, root, tag)
			}
			if tc.data != "" {
				recordUpgrade(t, root, tc.data)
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
	t.Parallel()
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
			t.Parallel()
			root := treeOnce(t, "release without data", func(root string) {
				writeFile(t, filepath.Join(root, versionFile), "1.1.0\n")
				release(t, root, "v1.0.0-rc.1")
				release(t, root, "v1.0.0")
				recordUpgrade(t, root, "1.0.0-rc.1")
			})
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
	t.Parallel()
	root := guardTree(t, "1.1.0", GoAPIFile, nil)
	release(t, root, "v1.0.0")
	recordUpgrade(t, root, "1.0.0")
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
	t.Parallel()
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
			t.Parallel()
			commit := func(root, file, content, subject string) {
				t.Helper()
				writeFile(t, filepath.Join(root, file), content)
				commitAs(t, root, subject)
			}
			root := treeOnce(t, "tagged release", func(root string) {
				writeFile(t, filepath.Join(root, versionFile), "1.0.0\n")
				release(t, root, "v1.0.0-rc.1")
				recordUpgrade(t, root, "1.0.0-rc.1")
				commit(root, "backup/go.mod", dropped, "chore(release): v1.0.0")
				runGit(t, root, "tag", "v1.0.0")
			})
			commit(root, tc.file, released, tc.subject)
			if tc.again {
				commit(root, "backup/go.mod", dropped, subject)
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

// recordedTree makes a repository with the version, whose main branch has the
// data of release 1.0.0 and one object in each of storedDirs.
func recordedTree(t *testing.T, version string) string {
	t.Helper()
	return treeOnce(t, "recorded data "+version, func(root string) {
		writeFile(t, filepath.Join(root, versionFile), version+"\n")
		files := []string{UpgradeDir + "/1.0.0/upgrade/object", UpgradeDir + "/1.0.0.commit"}
		for _, dir := range storedDirs {
			files = append(files, dir+"/store/object")
		}
		for _, file := range files {
			writeFile(t, filepath.Join(root, file), "old")
		}
		commitAll(t, root, true)
	})
}

// TestCheckUpgradeUnchanged changes the recorded data in the working tree, as
// a pull request does that changes the reader together with it.
func TestCheckUpgradeUnchanged(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			root := recordedTree(t, tc.version)
			switch {
			case tc.name == "removed":
				if err := os.Remove(filepath.Join(root, tc.file)); err != nil {
					t.Fatal(err)
				}
			case tc.file != "":
				writeFile(t, filepath.Join(root, tc.file), tc.content)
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
	t.Parallel()
	release := UpgradeDir + "/1.0.0"
	for _, linked := range []string{
		path.Dir(UpgradeDir), UpgradeDir, release, release + "/upgrade", release + "/upgrade/object", release + ".commit",
		storedDirs[0], storedDirs[1] + "/store", storedDirs[2] + "/store/object",
	} {
		t.Run(linked, func(t *testing.T) {
			t.Parallel()
			root := recordedTree(t, "1.0.0")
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
	t.Parallel()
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
