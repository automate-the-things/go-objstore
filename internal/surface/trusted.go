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
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// trustedBaseline returns the baseline file at the merge base of HEAD and the
// protected main branch, and the commit it comes from. The content is nil when
// that commit does not have the file, which is so for a new surface.
func trustedBaseline(root, file string) (content []byte, commit string, err error) {
	out, err := git(root, "merge-base", "HEAD", trustedRef)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
	}
	commit = strings.TrimSpace(string(out))
	// An empty list tells a missing file from an object git cannot read.
	names, err := git(root, "ls-tree", "--name-only", commit, "--", file)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
	}
	if len(names) == 0 {
		return nil, commit, nil
	}
	content, err = git(root, "show", commit+":./"+file)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
	}
	return content, commit, nil
}

// checkNotReopened refuses version, which is not frozen, when the main branch
// has a frozen version of the same or a later major version. Without that, a
// change could move VERSION back to an alpha and remove what it likes.
//
// A tree without the main branch, such as a source archive or a clone of one
// commit, passes: before the freeze the guards need no history. Under the
// freeze they do, so a workflow that runs them has it by then.
func checkNotReopened(root, version string, freeze Freeze) error {
	if _, err := git(root, "rev-parse", "--verify", "--quiet", trustedRef+"^{commit}"); err != nil {
		return nil //nolint:nilerr // see above
	}
	content, commit, err := trustedBaseline(root, versionFile)
	if err != nil {
		return fmt.Errorf("%s has %w", versionFile, err)
	}
	if content == nil {
		return nil // the first version
	}
	trusted := strings.TrimSpace(string(content))
	was, err := FreezeAt(trusted)
	if err != nil {
		return fmt.Errorf("%s at commit %s of the main branch: %w", versionFile, commit, err)
	}
	if was.Frozen && freeze.next <= was.next {
		return fmt.Errorf("version %s %w: commit %s of the main branch has version %s\n"+
			"an incompatible change needs version %s", version, errReopened, commit, trusted, was.Next)
	}
	return nil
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
