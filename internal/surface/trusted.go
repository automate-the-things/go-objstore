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
