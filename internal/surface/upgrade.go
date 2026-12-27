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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	// UpgradeDir holds one data directory for each release, named by its
	// version. TestConformanceUpgrade in api/sdks/go serves each of them with
	// the current server.
	UpgradeDir = "api/surface/upgrade"

	changelogFile = "CHANGELOG.md"
)

var releaseHeading = regexp.MustCompile(`(?m)^## \[(\d[^\]\n]*)\]`)

// CheckUpgradeData reports a missing data directory of the previous release.
// It is required once the current version is frozen, if both have the same
// major version, whether the previous release was frozen or not. The previous release is the first one in the changelog that is
// not the current version, or the current version itself once that is released
// and the tree has moved on from the release commit, which released reports.
func CheckUpgradeData(fsys fs.FS, released func(version string) (bool, error)) error {
	version, err := Source{File: versionFile}.Read(fsys)
	if err != nil {
		return err
	}
	current, err := FreezeAt(version)
	if err != nil {
		return fmt.Errorf("%s: %w", versionFile, err)
	}
	if !current.Frozen {
		return nil
	}
	changelog, err := fs.ReadFile(fsys, changelogFile)
	if err != nil {
		return err
	}
	for _, m := range releaseHeading.FindAllSubmatch(changelog, -1) {
		release := string(m[1])
		if release == version {
			after, err := released(version)
			if err != nil {
				return fmt.Errorf("has version %s been released: %w", version, err)
			}
			if !after {
				continue
			}
		}
		previous, err := FreezeAt(release)
		if err != nil {
			return fmt.Errorf("%s: %w", changelogFile, err)
		}
		if previous.Next != current.Next {
			return nil
		}
		dir := path.Join(UpgradeDir, release)
		if entries, err := fs.ReadDir(fsys, dir); err != nil || len(entries) == 0 {
			return fmt.Errorf("version %s must read the data of release %s, and %s %w: "+
				"run `make upgrade-data FROM=<tag of %s>` and commit it", version, release, dir, errNoUpgradeData, release)
		}
		return nil
	}
	return nil
}

// ReleasedBefore reports whether the tag of version exists and HEAD of the
// repository at root is another commit, so the tree holds development after the
// release. A repository without any tag cannot answer, which is an error.
func ReleasedBefore(root, version string) (bool, error) {
	tags, err := git(root, "tag", "--list")
	if err != nil {
		return false, fmt.Errorf("list the release tags: %w", err)
	}
	if len(tags) == 0 {
		return false, fmt.Errorf("%w: run `git fetch --tags` (`fetch-depth: 0` in a workflow)", errNoTags)
	}
	tag := "v" + version
	if !slices.Contains(strings.Fields(string(tags)), tag) {
		return false, nil
	}
	commits, err := git(root, "rev-parse", "refs/tags/"+tag+"^{commit}", "HEAD")
	if err != nil {
		return false, fmt.Errorf("compare HEAD with %s: %w", tag, err)
	}
	ids := strings.Fields(string(commits))
	return len(ids) != 2 || ids[0] != ids[1], nil
}

// CheckUpgradeUnchanged refuses, under the freeze, a change to the recorded
// data of a release that the main branch has: a changed, removed or added file.
// The data of a new release can be added.
func CheckUpgradeUnchanged(root string) error {
	version, err := Source{File: versionFile}.Read(os.DirFS(root))
	if err != nil {
		return err
	}
	current, err := FreezeAt(version)
	if err != nil {
		return fmt.Errorf("%s: %w", versionFile, err)
	}
	if !current.Frozen {
		return nil
	}
	_, commit, err := trustedBaseline(root, versionFile)
	if err != nil {
		return fmt.Errorf("%s has %w", UpgradeDir, err)
	}
	out, err := git(root, "ls-tree", "-r", "-z", "--name-only", commit, "--", UpgradeDir)
	if err != nil {
		return fmt.Errorf("list %s on the main branch: %w", UpgradeDir, err)
	}
	// release returns the version that a file of UpgradeDir belongs to.
	release := func(file string) string {
		name, _, _ := strings.Cut(strings.TrimPrefix(file, UpgradeDir+"/"), "/")
		return strings.TrimSuffix(name, ".commit")
	}
	recorded, releases := map[string]bool{}, map[string]bool{}
	var errs []error
	for file := range strings.SplitSeq(string(out), "\x00") {
		if file == "" {
			continue
		}
		recorded[file], releases[release(file)] = true, true
		was, err := git(root, "show", commit+":./"+file)
		if err != nil {
			return fmt.Errorf("read %s on the main branch: %w", file, err)
		}
		now, err := os.ReadFile(filepath.Join(root, file)) // #nosec G304 -- a file the main branch names
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %w: %w", file, errUpgradeChanged, err))
		} else if !bytes.Equal(was, now) {
			errs = append(errs, fmt.Errorf("%s %w", file, errUpgradeChanged))
		}
	}
	if len(releases) > 0 {
		err = fs.WalkDir(os.DirFS(root), UpgradeDir, func(file string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && !recorded[file] && releases[release(file)] {
				errs = append(errs, fmt.Errorf("%s was added: the data %w", file, errUpgradeChanged))
			}
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("walk %s: %w", UpgradeDir, err))
		}
	}
	return errors.Join(errs...)
}
