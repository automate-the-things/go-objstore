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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// versionFile holds the project's version, which also marks the freeze.
const versionFile = "VERSION"

var semver = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)

// Freeze says whether a version allows an incompatible change.
type Freeze struct {
	// Frozen is set when it does not.
	Frozen bool
	// Next is the first version after it that does.
	Next string
}

// FreezeAt returns the freeze state of version. A version without the
// pre-release identifier "alpha" is frozen. An alpha version that follows a
// release of its own major version, such as 1.1.0-alpha, is frozen too:
// nothing is removed inside a major version.
func FreezeAt(version string) (Freeze, error) {
	m := semver.FindStringSubmatch(version)
	if m == nil {
		return Freeze{}, fmt.Errorf("%q is not a semantic version", version)
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return Freeze{}, fmt.Errorf("version %q: %w", version, err)
	}
	alpha := slices.Contains(strings.Split(m[4], "."), "alpha")
	insideMajor := major > 0 && (m[2] != "0" || m[3] != "0")
	return Freeze{Frozen: !alpha || insideMajor, Next: fmt.Sprintf("%d.0.0-alpha", major+1)}, nil
}

// Difference is what changed between a baseline and the current surface.
type Difference interface {
	fmt.Stringer
	// Empty reports whether nothing changed.
	Empty() bool
	// Incompatible reports whether the change can break a user.
	Incompatible() bool
}

// Guard compares one public surface with its committed baseline.
type Guard struct {
	// What names the surface in messages.
	What string
	// File is the baseline's path from the repository root.
	File string
	// Current is the baseline of the current tree.
	Current []byte
	// Compare returns the difference from the committed baseline to Current.
	// A committed baseline it cannot read is an error.
	Compare func(committed []byte) (Difference, error)
}

// Run records the current surface in the repository at root when update is
// set, and otherwise compares it with the committed baseline.
func (g Guard) Run(root string, update bool) error {
	version, err := Source{File: versionFile}.Read(os.DirFS(root))
	if err != nil {
		return err
	}
	freeze, err := FreezeAt(version)
	if err != nil {
		return fmt.Errorf("%s: %w", versionFile, err)
	}
	if update {
		return g.record(root, version, freeze)
	}
	return g.check(root, version, freeze)
}

func (g Guard) check(root, version string, freeze Freeze) error {
	d, err := g.compare(root)
	switch {
	case err != nil:
		return err
	case d.Empty():
		return nil
	case d.Incompatible() && freeze.Frozen:
		return g.refusal(d, version, freeze)
	case d.Incompatible():
		return fmt.Errorf("the %s has an incompatible change:\n%s"+
			"undo it or, if it is intended, run `make surface-update` to record it in %s", g.What, d, g.File)
	default:
		return fmt.Errorf("the %s has a compatible addition that is not recorded:\n%s"+
			"run `make surface-update` to record it in %s", g.What, d, g.File)
	}
}

// record writes the baseline. Under the freeze it needs the committed one,
// so that deleting the file is no way around the refusal.
func (g Guard) record(root, version string, freeze Freeze) error {
	if freeze.Frozen {
		d, err := g.compare(root)
		if err != nil {
			return fmt.Errorf("version %s is frozen, and the baseline cannot be compared: %w", version, err)
		}
		if d.Incompatible() {
			return g.refusal(d, version, freeze)
		}
	}
	return os.WriteFile(filepath.Join(root, g.File), g.Current, 0o600)
}

func (g Guard) refusal(d Difference, version string, freeze Freeze) error {
	return fmt.Errorf("the %s has an incompatible change, and version %s is frozen:\n%s"+
		"undo it: %s can record it only from version %s on", g.What, version, d, g.File, freeze.Next)
}

func (g Guard) compare(root string) (Difference, error) {
	committed, err := os.ReadFile(filepath.Join(root, g.File)) // #nosec G304 -- a path fixed in the caller's code
	if err != nil {
		return nil, err
	}
	d, err := g.Compare(committed)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", g.File, err)
	}
	return d, nil
}

// LineGuard is a guard whose baseline is a list of lines; see LineDiff.
func LineGuard(what, file string, lines []string) Guard {
	return Guard{
		What: what, File: file,
		Current: []byte(strings.Join(lines, "\n") + "\n"),
		Compare: func(committed []byte) (Difference, error) {
			old, err := parseLines(string(committed))
			if err != nil {
				return nil, err
			}
			return CompareLines(old, lines), nil
		},
	}
}

func parseLines(text string) ([]string, error) {
	body, ended := strings.CutSuffix(text, "\n")
	if !ended {
		return nil, errors.New("the last line has no end")
	}
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if symbolOf(line) == "" || kindOf(line) == "" {
			return nil, fmt.Errorf("line %d names no symbol and kind", i+1)
		}
	}
	return lines, nil
}
