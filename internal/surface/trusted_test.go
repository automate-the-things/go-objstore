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
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
)

// fixtureConfig is the git configuration of the repositories that the tests
// make. Without the last setting each commit starts git two more times.
const fixtureConfig = `[user]
	name = t
	email = t@example.com
[commit]
	gpgsign = false
[core]
	hooksPath = /dev/null
[maintenance]
	auto = false
`

// builtTree is a tree that treeOnce holds in memory.
type builtTree struct {
	once  sync.Once
	files fstest.MapFS
}

// builtTrees holds the *builtTree of each name.
var builtTrees sync.Map

// treeOnce returns a new directory with the tree that build makes. The tests
// need few different repositories, and git makes each one with several
// processes, so build runs once for each name and every later call gets a copy.
func treeOnce(t *testing.T, name string, build func(root string)) string {
	t.Helper()
	root := t.TempDir()
	entry, _ := builtTrees.LoadOrStore(name, new(builtTree))
	tree := entry.(*builtTree)
	tree.once.Do(func() {
		dir := t.TempDir()
		build(dir)
		files, err := readTree(dir)
		if err != nil {
			t.Fatal(err)
		}
		tree.files = files
	})
	if tree.files == nil {
		t.Fatalf("the test that built the tree %q failed", name)
	}
	if err := os.CopyFS(root, tree.files); err != nil {
		t.Fatal(err)
	}
	return root
}

// readTree reads the directories and the regular files of root.
func readTree(root string) (fstest.MapFS, error) {
	files, source := fstest.MapFS{}, os.DirFS(root)
	err := fs.WalkDir(source, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		file := &fstest.MapFile{Mode: info.Mode()}
		if !d.IsDir() {
			file.Data, err = fs.ReadFile(source, name)
		}
		files[name] = file
		return err
	})
	return files, err
}

// commitAll commits the whole tree at root, and makes the commit the main
// branch of origin when main is set.
func commitAll(t *testing.T, root string, main bool) {
	t.Helper()
	commitAs(t, root, "t")
	if main {
		runGit(t, root, "update-ref", trustedRef, "HEAD")
	}
}

// commitAs commits the whole tree at root with the message. It makes the
// repository when there is none.
func commitAs(t *testing.T, root, message string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(root, ".git")); os.IsNotExist(err) {
		empty := treeOnce(t, "empty repository", func(dir string) {
			runGit(t, dir, "init", "--quiet", "--template=")
			config := filepath.Join(dir, ".git", "config")
			writeFile(t, config, readFile(t, config)+fixtureConfig)
		})
		if err := os.Rename(filepath.Join(empty, ".git"), filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, root, "add", "--all")
	runGit(t, root, "commit", "--quiet", "--allow-empty", "--message="+message)
}

func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	if _, err := git(root, args...); err != nil {
		t.Fatal(err)
	}
}

// TestTrustedBaseline edits the baseline in the working tree, as a pull
// request does that changes the code and the baseline together.
func TestTrustedBaseline(t *testing.T) {
	const run, stop, wait = "m/p.Run func()\n", "m/p.Stop func()\n", "m/p.Wait func()\n"
	for _, tc := range []struct {
		name, version string
		// trusted is the baseline on the main branch, and edited the one in the
		// tree, which is also the current surface.
		trusted, edited string
		want            string
	}{
		{"frozen, removed in both", "1.0.0", run + stop, run, "m/p.Stop"},
		{"frozen, changed in both", "1.0.0", run, "m/p.Run func(int)\n", "m/p.Run func(int)"},
		{"frozen, added in both", "1.0.0", run, run + stop, ""},
		{"frozen, new surface", "1.0.0", "", run, ""},
		{"frozen, damaged on main", "1.0.0", "m/p", run, "of the main branch: the last line has no end"},
		{"alpha, removed in both", "1.0.0-alpha", run + stop, run, ""},
	} {
		for mode, update := range map[string]bool{"check": false, "update": true} {
			t.Run(tc.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				var trusted []byte
				if tc.trusted != "" {
					trusted = []byte(tc.trusted)
				}
				root := guardTree(t, tc.version, GoAPIFile, trusted)
				writeFile(t, filepath.Join(root, GoAPIFile), tc.edited)
				lines, err := parseLines(tc.edited)
				if err != nil {
					t.Fatal(err)
				}
				err = LineGuard("exported Go API", GoAPIFile, lines).Run(root, update)
				if tc.want != "" {
					wantErr(t, err, tc.want)
				} else if err != nil {
					t.Error(err)
				}
			})
		}
	}

	same := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Run func()"})
	t.Run("the first baseline of a new surface", func(t *testing.T) {
		root := guardTree(t, "1.0.0", GoAPIFile, nil)
		if err := same.Run(root, true); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(root, GoAPIFile)); got != run {
			t.Errorf("the baseline is %q, want %q", got, run)
		}
		if err := same.Run(root, false); err != nil {
			t.Error(err)
		}
	})
	t.Run("a deleted baseline is not a new surface", func(t *testing.T) {
		for _, committed := range []bool{false, true} {
			root := guardTree(t, "1.0.0", GoAPIFile, []byte(run+stop))
			if err := os.Remove(filepath.Join(root, GoAPIFile)); err != nil {
				t.Fatal(err)
			}
			if committed {
				commitAll(t, root, false)
			}
			wantErr(t, same.Run(root, true), "cannot be compared")
			if _, err := os.Stat(filepath.Join(root, GoAPIFile)); !os.IsNotExist(err) {
				t.Errorf("the refused update wrote the baseline: %v", err)
			}
		}
	})
	t.Run("a commit of the branch is not trusted", func(t *testing.T) {
		root := guardTree(t, "1.0.0", GoAPIFile, []byte(run+stop))
		writeFile(t, filepath.Join(root, GoAPIFile), run)
		commitAll(t, root, false)
		wantErr(t, same.Run(root, false), "m/p.Stop")
	})
	t.Run("main moved on", func(t *testing.T) {
		root := guardTree(t, "1.0.0", GoAPIFile, []byte(run))
		if _, err := git(root, "branch", "row"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, GoAPIFile), run+wait)
		commitAll(t, root, true)
		if _, err := git(root, "checkout", "--quiet", "row"); err != nil {
			t.Fatal(err)
		}
		if err := same.Run(root, false); err != nil {
			t.Error(err)
		}
	})
	t.Run("in a git hook", func(t *testing.T) {
		root := guardTree(t, "1.0.0", GoAPIFile, []byte(run))
		t.Setenv("GIT_DIR", filepath.Join(root, "none"))
		if err := same.Run(root, false); err != nil {
			t.Error(err)
		}
	})
}

// TestFrozenMajorIsNotReopened moves VERSION in the working tree away from the
// version on the main branch, together with a removal in the code and the
// baseline.
func TestFrozenMajorIsNotReopened(t *testing.T) {
	t.Parallel()
	const run, stop = "m/p.Run func()\n", "m/p.Stop func()\n"
	guard := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Run func()"})
	for _, tc := range []struct{ main, proposed, want string }{
		{"1.0.0", "1.0.0-alpha", "version 1.0.0-alpha reopens a frozen major version"},
		{"1.0.0-rc.1", "1.0.0-alpha", "version 2.0.0-alpha"},
		{"1.0.0-beta", "1.0.0-alpha.2", "has version 1.0.0-beta"},
		{"1.1.0-alpha", "1.0.0-alpha", "has version 1.1.0-alpha"},
		{"2.0.0", "1.0.0-alpha", "version 3.0.0-alpha"},
		{"1.2.0", "0.9.0-alpha", "version 2.0.0-alpha"},
		{"1.x", "1.0.0-alpha", "of the main branch"},
		{"2.0.0-alpha", "1.0.0-alpha", "version 1.0.0-alpha goes back to an earlier major version"},
		{"1.0.0-alpha", "0.9.3-alpha", "has version 1.0.0-alpha"},
		{"1.0.0", "2.0.0-alpha", ""},
		{"1.0.0-alpha", "1.0.0-alpha.2", ""},
		{"0.9.0-alpha", "0.9.1-alpha", ""},
	} {
		for mode, update := range map[string]bool{"check": false, "update": true} {
			t.Run(tc.main+" to "+tc.proposed+", "+mode, func(t *testing.T) {
				t.Parallel()
				root := guardTree(t, tc.main, GoAPIFile, []byte(run+stop))
				writeFile(t, filepath.Join(root, versionFile), tc.proposed+"\n")
				committed := run + stop
				if !update {
					committed = run
				}
				writeFile(t, filepath.Join(root, GoAPIFile), committed)
				err := guard.Run(root, update)
				if tc.want == "" {
					if err != nil {
						t.Error(err)
					}
					return
				}
				wantErr(t, err, tc.want)
				if got := readFile(t, filepath.Join(root, GoAPIFile)); got != committed {
					t.Errorf("the refused run left the baseline %q, want %q", got, committed)
				}
			})
		}
	}
}

// TestReleasedMajorStaysClosed follows the main branch from a release to the
// next major version, which removes a function, and then moves VERSION back.
// TestVersionGoesBack moves VERSION in the working tree away from the version
// on the main branch and changes nothing else, so that only the step between
// the two versions can be refused.
func TestVersionGoesBack(t *testing.T) {
	t.Parallel()
	const run = "m/p.Run func()\n"
	guard := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Run func()"})
	for _, tc := range []struct {
		main, proposed string
		back           bool
	}{
		{"1.0.1", "1.0.1-alpha", true},
		{"1.1.0", "1.1.0-alpha.3", true},
		{"1.0.0", "1.0.0-rc.1", true},
		{"1.0.0-rc.10", "1.0.0-rc.9", true},
		{"1.0.0-rc.1", "1.0.0-rc", true},
		{"1.0.0-rc.1", "1.0.0-rc.0", true},
		{"1.0.0-rc.x", "1.0.0-rc.1", true},
		{"1.0.10", "1.0.9", true},
		{"1.1.0-alpha", "1.0.2", true},
		{"1.0.1", "1.0.1", false},
		{"1.0.1", "1.0.2-alpha", false},
		{"1.0.1", "1.1.0-alpha", false},
		{"1.0.1", "2.0.0-alpha", false},
		{"1.0.1-alpha", "1.0.1", false},
		{"1.0.0-rc.9", "1.0.0-rc.10", false},
		{"1.0.0-rc.1", "1.0.0-rc.x", false},
		{"1.0.0-alpha.2", "1.0.0-alpha", false},
	} {
		for mode, update := range map[string]bool{"check": false, "update": true} {
			t.Run(tc.main+" to "+tc.proposed+", "+mode, func(t *testing.T) {
				t.Parallel()
				root := guardTree(t, tc.main, GoAPIFile, []byte(run))
				writeFile(t, filepath.Join(root, versionFile), tc.proposed+"\n")
				err := guard.Run(root, update)
				if tc.back {
					wantErr(t, err, "version "+tc.proposed+" goes back to an earlier version")
					wantErr(t, err, "has version "+tc.main)
				} else if err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// TestFirstVersionOfMajor moves VERSION to a frozen version, together with a
// removal, a lost baseline, or both, which only a new major version can have.
func TestFirstVersionOfMajor(t *testing.T) {
	t.Parallel()
	const run, stop = "m/p.Run func()\n", "m/p.Stop func()\n"
	guard := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Run func()"})
	for _, tc := range []struct{ main, proposed, want string }{
		{"1.4.2", "2.0.0-rc.1", ""},
		{"1.4.2", "2.0.0", ""},
		{"1.0.0-alpha", "2.0.0-rc.1", ""},
		{"0.9.3-alpha", "1.0.0-rc.1", ""},
		{"1.4.2", "1.5.0", "version 1.5.0 is frozen"},
		{"1.4.2", "1.5.0-rc.1", "version 1.5.0-rc.1 is frozen"},
		{"2.0.0-alpha", "2.0.0-rc.1", "version 2.0.0-rc.1 is frozen"},
		{"2.0.0-rc.1", "2.0.0-rc.2", "version 2.0.0-rc.2 is frozen"},
	} {
		for _, step := range []struct {
			name      string
			committed string // the baseline of the tree
			lost      bool   // the tree lacks another baseline of the main branch
			update    bool
		}{
			{name: "check", committed: run},
			{name: "update", committed: run + stop, update: true},
			{name: "update of an edited baseline", committed: run, update: true},
			{name: "lost baseline", committed: run, lost: true},
		} {
			t.Run(tc.main+" to "+tc.proposed+", "+step.name, func(t *testing.T) {
				t.Parallel()
				trusted := run + stop
				if step.lost {
					trusted = run
				}
				root := guardTree(t, tc.main, GoAPIFile, []byte(trusted))
				if step.lost {
					other := filepath.Join(root, filepath.Dir(GoAPIFile), "other.txt")
					writeFile(t, other, run)
					commitAll(t, root, true)
					if err := os.Remove(other); err != nil {
						t.Fatal(err)
					}
				}
				writeFile(t, filepath.Join(root, versionFile), tc.proposed+"\n")
				writeFile(t, filepath.Join(root, GoAPIFile), step.committed)
				err := guard.Run(root, step.update)
				if tc.want != "" {
					wantErr(t, err, tc.want)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := readFile(t, filepath.Join(root, GoAPIFile)); got != run {
					t.Errorf("the baseline is %q, want %q", got, run)
				}
				// On the main branch, the surface of the new version is frozen.
				commitAll(t, root, true)
				removed := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Wait func()"})
				wantErr(t, removed.Run(root, true), "version "+tc.proposed+" is frozen")
			})
		}
	}
}

func TestReleasedMajorStaysClosed(t *testing.T) {
	t.Parallel()
	const run, stop = "m/p.Run func()\n", "m/p.Stop func()\n"
	guard := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Run func()"})
	root := guardTree(t, "1.0.0", GoAPIFile, []byte(run+stop))
	writeFile(t, filepath.Join(root, versionFile), "2.0.0-alpha\n")
	if err := guard.Run(root, true); err != nil {
		t.Fatalf("the next major version: %v", err)
	}
	commitAll(t, root, true)
	for _, version := range []string{"1.0.0-alpha", "1.0.0", "1.1.0-alpha", "1.1.0"} {
		writeFile(t, filepath.Join(root, versionFile), version+"\n")
		for _, update := range []bool{false, true} {
			err := guard.Run(root, update)
			if err == nil {
				t.Errorf("version %s passes without m/p.Stop, update %v", version, update)
				continue
			}
			wantErr(t, err, "commit ")
			wantErr(t, err, "has version 2.0.0-alpha")
		}
	}
}

// TestTrustedBaselineWithoutHistory proves that a frozen guard never passes
// because it cannot see the main branch.
func TestTrustedBaselineWithoutHistory(t *testing.T) {
	t.Setenv("CI", "")
	const run = "m/p.Run func()\n"
	guard := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Run func()"})
	for _, tc := range []struct {
		name    string
		destroy func(t *testing.T, root string)
		// alpha is the error before the freeze. Empty means there is none.
		alpha string
	}{
		{"no repository", func(t *testing.T, root string) {
			t.Helper()
			if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"no main branch", func(t *testing.T, root string) {
			t.Helper()
			if _, err := git(root, "update-ref", "-d", trustedRef); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"no common commit", func(t *testing.T, root string) {
			t.Helper()
			if _, err := git(root, "checkout", "--quiet", "--orphan", "other"); err != nil {
				t.Fatal(err)
			}
			// The same tree in the same second would be the same commit.
			writeFile(t, filepath.Join(root, "other"), "")
			commitAll(t, root, false)
		}, "git fetch origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := guardTree(t, "1.0.0", GoAPIFile, []byte(run))
			tc.destroy(t, root)
			for _, update := range []bool{false, true} {
				err := guard.Run(root, update)
				wantErr(t, err, "git fetch origin")
				wantErr(t, err, "fetch-depth: 0")
			}
			writeFile(t, filepath.Join(root, versionFile), "1.0.0-alpha\n")
			err := guard.Run(root, false)
			if tc.alpha != "" {
				wantErr(t, err, tc.alpha)
			} else if err != nil {
				t.Errorf("before the freeze: %v", err)
			}
		})
	}
}

// TestRollbackGuardFailsClosed proves that the check for a reopened major
// version does not pass because git failed, nor in CI because the main branch
// is missing.
func TestRollbackGuardFailsClosed(t *testing.T) {
	guard := LineGuard("exported Go API", GoAPIFile, []string{"m/p.Run func()"})
	newTree := func(t *testing.T) string {
		t.Helper()
		return guardTree(t, "1.0.0-alpha", GoAPIFile, []byte("m/p.Run func()\n"))
	}

	t.Run("unreadable repository", func(t *testing.T) {
		t.Setenv("CI", "")
		root := newTree(t)
		if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, ".git"), "not a repository\n")
		wantErr(t, guard.Run(root, false), errNoTrustedBase.Error())
	})
	t.Run("no main branch in CI", func(t *testing.T) {
		t.Setenv("CI", "true")
		root := newTree(t)
		if _, err := git(root, "update-ref", "-d", trustedRef); err != nil {
			t.Fatal(err)
		}
		wantErr(t, guard.Run(root, false), "git fetch origin")
	})
}
