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
	"fmt"
	"io/fs"
	"path"
	"regexp"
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
// not the current version.
func CheckUpgradeData(fsys fs.FS) error {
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
			continue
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
