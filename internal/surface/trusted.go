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
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// trustedRef is the protected main branch. A pull request cannot move it.
	trustedRef = "refs/remotes/origin/main"

	// fetchTrusted says how to get the history that trustedBaseline reads.
	fetchTrusted = "run `git fetch origin +refs/heads/main:" + trustedRef + "`, " +
		"with `--unshallow` in a shallow clone (`fetch-depth: 0` in a workflow)"

	gitTimeout = time.Minute
)

// These refuse a version that main has already moved on from.
var (
	errEarlierMajor   = errors.New("goes back to an earlier major version")
	errEarlierVersion = errors.New("goes back to an earlier version")
)

// trustedBaseline returns the baseline file at the merge base of HEAD and the
// protected main branch, and the commit it comes from. The content is nil when
// that commit does not have the file, which is so for a new surface.
//
// The baseline of a later major version is an error: it has lost what that
// version removed, so it cannot show what the version of the tree must keep.
func trustedBaseline(root, file string) (content []byte, commit string, err error) {
	commit, err = trustedCommit(root)
	if err != nil {
		return nil, "", err
	}
	trusted, was, err := trustedVersion(root, commit)
	if err != nil {
		return nil, "", err
	}
	if trusted != "" {
		version, err := Source{File: versionFile}.Read(os.DirFS(root))
		if err != nil {
			return nil, "", err
		}
		current, err := FreezeAt(version)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", versionFile, err)
		}
		if current.next < was.next {
			return nil, "", fmt.Errorf("%w: commit %s of the main branch has version %s, and version %s %w",
				errNoTrustedBase, commit, trusted, version, errEarlierMajor)
		}
	}
	content, err = fileAt(root, commit, file)
	if err != nil {
		return nil, "", err
	}
	return content, commit, nil
}

// trustedCommit returns the merge base of HEAD and the protected main branch.
func trustedCommit(root string) (string, error) {
	out, err := git(root, "merge-base", "HEAD", trustedRef)
	if err != nil {
		return "", fmt.Errorf("%w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
	}
	return strings.TrimSpace(string(out)), nil
}

// trustedVersion returns the version of the tree at commit and its freeze
// state. The version is empty when that tree has none.
func trustedVersion(root, commit string) (string, Freeze, error) {
	content, err := fileAt(root, commit, versionFile)
	if err != nil || content == nil {
		return "", Freeze{}, err
	}
	version := strings.TrimSpace(string(content))
	freeze, err := FreezeAt(version)
	if err != nil {
		return "", Freeze{}, fmt.Errorf("%s at commit %s of the main branch: %w", versionFile, commit, err)
	}
	return version, freeze, nil
}

// fileAt returns the content of file at commit, or nil when it is not there.
func fileAt(root, commit, file string) ([]byte, error) {
	// An empty list tells a missing file from an object git cannot read.
	names, err := git(root, "ls-tree", "--name-only", commit, "--", file)
	if err != nil {
		return nil, fmt.Errorf("%w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
	}
	if len(names) == 0 {
		return nil, nil
	}
	content, err := git(root, "show", commit+":./"+file)
	if err != nil {
		return nil, fmt.Errorf("%w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
	}
	return content, nil
}

// checkVersionStep refuses the step from the version on the main branch to
// version when it goes back: to an earlier major version, from a frozen version
// to one that is not frozen, or from a frozen version to any earlier one, such
// as 1.0.1 to 1.0.1-alpha. Without that, a change could move VERSION back to an
// alpha and remove what it likes, or take back a release. The step from one
// alpha before the freeze to another one of the same major version is free.
//
// A tree without the main branch, such as a source archive or a clone of one
// commit, passes: before the freeze the guards need no history. Under the
// freeze trustedBaseline refuses such a tree.
func checkVersionStep(root, version string, freeze Freeze) error {
	ref, err := hasTrustedRef(root)
	if err != nil {
		return fmt.Errorf("%s has %w", versionFile, err)
	}
	if !ref {
		return nil
	}
	commit, err := trustedCommit(root)
	if err != nil {
		return fmt.Errorf("%s has %w", versionFile, err)
	}
	trusted, was, err := trustedVersion(root, commit)
	if err != nil {
		return err
	}
	switch {
	case trusted == "":
		return nil // the first version
	case was.Frozen && !freeze.Frozen && freeze.next <= was.next:
		return fmt.Errorf("version %s %w: commit %s of the main branch has version %s\n"+
			"an incompatible change needs version %s", version, errReopened, commit, trusted, was.Next)
	case freeze.next < was.next:
		return fmt.Errorf("version %s %w: commit %s of the main branch has version %s",
			version, errEarlierMajor, commit, trusted)
	case was.Frozen && compareVersions(version, trusted) < 0:
		return fmt.Errorf("version %s %w: commit %s of the main branch has version %s",
			version, errEarlierVersion, commit, trusted)
	}
	return nil
}

// compareVersions compares a and b, which semver matches, by the precedence of
// Semantic Versioning: a pre-release comes before its release.
func compareVersions(a, b string) int {
	x, y := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	if c := slices.CompareFunc(x[1:4], y[1:4], compareNumbers); c != 0 {
		return c
	}
	if x[4] == "" || y[4] == "" {
		return cmp.Compare(len(y[4]), len(x[4]))
	}
	return slices.CompareFunc(strings.Split(x[4], "."), strings.Split(y[4], "."), func(a, b string) int {
		aNumber, bNumber := strings.Trim(a, "0123456789") == "", strings.Trim(b, "0123456789") == ""
		switch {
		case aNumber && bNumber:
			return compareNumbers(a, b)
		case aNumber:
			return -1
		case bNumber:
			return 1
		}
		return strings.Compare(a, b)
	})
}

// compareNumbers compares two decimal numbers of any size.
func compareNumbers(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

// hasTrustedRef reports whether root can be compared with the main branch. It
// is false without an error only where that is expected: a tree that is no
// repository, such as a source archive, and outside CI a repository without
// the branch. Every other failure to read it is an error.
func hasTrustedRef(root string) (bool, error) {
	repository, err := findRepository(root)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errNoTrustedBase, err)
	}
	if !repository {
		return false, nil
	}
	_, err = git(root, "rev-parse", "--verify", "--quiet", trustedRef+"^{commit}")
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	// --quiet exits with 1 and no message for a ref that does not exist.
	if errors.As(err, &exit) && exit.ExitCode() == 1 && os.Getenv("CI") == "" {
		return false, nil
	}
	return false, fmt.Errorf("%w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
}

// findRepository reports whether root or a directory above it has a .git entry.
func findRepository(root string) (bool, error) {
	dir, err := filepath.Abs(root)
	if err != nil {
		return false, fmt.Errorf("resolve %s: %w", root, err)
	}
	for {
		_, err := os.Lstat(filepath.Join(dir, ".git"))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("look for a repository at %s: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}

// git runs a git command that only reads, in the repository that has root.
func git(root string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed commands and paths from the caller's code
	cmd.Dir = root
	// A git hook sets these, and they win over the directory.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"}, name)
	})
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(exit.Stderr))
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}
