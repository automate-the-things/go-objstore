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
	"testing"
	"testing/fstest"
)

// TestUpgradeData fails when the upgrade test has no data of the previous
// release, although the freeze requires it.
func TestUpgradeData(t *testing.T) {
	if err := CheckUpgradeData(os.DirFS("../..")); err != nil {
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
		{"first frozen version", "1.0.0-beta", "## [1.0.0-beta] - d\n## [1.0.0-alpha] - d\n", "", ""},
		{"frozen, no data", "1.0.0", "## [1.0.0] - d\n## [1.0.0-rc.1] - d\n", "", "release 1.0.0-rc.1"},
		{"frozen, data of another release", "1.1.0", "## [1.1.0] - d\n## [1.0.1] - d\n## [1.0.0] - d\n", "1.0.0", "release 1.0.1"},
		{"frozen, data", "1.1.0", "## [1.1.0] - d\n## [1.0.1] - d\n", "1.0.1", ""},
		{"alpha after a release", "1.1.0-alpha", "## [1.0.0] - d\n", "", "release 1.0.0"},
		{"version has no heading yet", "1.0.1", "## [1.0.0] - d\n", "", "release 1.0.0"},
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
			err := CheckUpgradeData(fsys)
			if tc.want != "" {
				wantErr(t, err, tc.want)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
	wantErr(t, CheckUpgradeData(fstest.MapFS{versionFile: file("1.0.0")}), changelogFile)
	wantErr(t, CheckUpgradeData(fstest.MapFS{}), versionFile)
}
