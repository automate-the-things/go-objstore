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
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// versionFile holds the project's version, which also marks the freeze.
const versionFile = "VERSION"

var semver = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)

// baselineDirs hold the baselines. A directory stays in the list when its
// baselines move, because the main branch may still have them there.
var baselineDirs = []string{path.Dir(ListFile), commandOutputDir}

// commandOutputDir has one file for each command and output format.
const commandOutputDir = "cmd/objstore/testdata/output"

var errBaselineGone = errors.New("the main branch has a baseline that the tree does not have")

// Freeze says whether a version allows an incompatible change.
type Freeze struct {
	// Frozen is set when it does not.
	Frozen bool
	// Next is the first version after it that does.
	Next string

	next int // the major version of Next
}

// FreezeAt returns the freeze state of version. A version without the
// pre-release identifier "alpha" is frozen. An alpha version that follows a
// release of its own major version, such as 1.1.0-alpha, is frozen too:
// nothing is removed inside a major version. The owner decided this rule: see
// question 1 in docs/plans/325.md.
func FreezeAt(version string) (Freeze, error) {
	m := semver.FindStringSubmatch(version)
	if m == nil {
		return Freeze{}, fmt.Errorf("%q %w", version, errNotSemver)
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return Freeze{}, fmt.Errorf("version %q: %w", version, err)
	}
	next := major + 1
	alpha := slices.Contains(strings.Split(m[4], "."), "alpha")
	insideMajor := major > 0 && (m[2] != "0" || m[3] != "0")
	return Freeze{Frozen: !alpha || insideMajor, Next: fmt.Sprintf("%d.0.0-alpha", next), next: next}, nil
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
	// Record is the command that writes the baseline. Empty stands for
	// `make surface-update`.
	Record string
	// before runs in an update that is accepted, before the baseline is
	// written. Its error leaves the baseline as it is.
	before func(root string) error
}

// Run records the current surface in the repository at root when update is
// set, and otherwise compares it with the committed baseline. Under the freeze
// both compare it also with the baseline of the main branch, so a change that
// edits the code and the baseline together is still refused. The freeze holds
// inside one major version: see startsMajor. A version that goes back from the
// one on the main branch is refused too, frozen or not: see checkVersionStep.
func (g Guard) Run(root string, update bool) error {
	version, err := Source{File: versionFile}.Read(os.DirFS(root))
	if err != nil {
		return err
	}
	freeze, err := FreezeAt(version)
	if err != nil {
		return fmt.Errorf("%s: %w", versionFile, err)
	}
	if err := checkVersionStep(root, version, freeze); err != nil {
		return err
	}
	if freeze.Frozen {
		starts, err := startsMajor(root, freeze)
		if err != nil {
			return fmt.Errorf("version %s is frozen, and %s has %w", version, g.File, err)
		}
		freeze.Frozen = !starts
	}
	if update {
		return g.record(root, version, freeze)
	}
	return g.check(root, version, freeze)
}

// startsMajor reports whether the main branch still has an earlier major
// version than the tree, whose freeze state is freeze. The baselines of that
// version do not bind the new one, so the change that starts a major version
// can remove what it likes, also when it starts with a version that is frozen,
// such as 2.0.0-rc.1. From the next change on the main branch has the baselines
// of the new version.
func startsMajor(root string, freeze Freeze) (bool, error) {
	commit, err := trustedCommit(root)
	if err != nil {
		return false, err
	}
	trusted, was, err := trustedVersion(root, commit)
	if err != nil {
		return false, err
	}
	return trusted != "" && was.next < freeze.next, nil
}

func (g Guard) check(root, version string, freeze Freeze) error {
	d, err := g.compare(root)
	if err != nil {
		return err
	}
	if freeze.Frozen {
		if err := g.checkFrozen(root, version, freeze, d); err != nil {
			return err
		}
	}
	command := cmp.Or(g.Record, "make surface-update")
	switch {
	case d.Empty():
		return nil
	case d.Incompatible():
		return fmt.Errorf("the %s %w:\n%s"+
			"undo it or, if it is intended, run `%s` to record it in %s",
			g.What, errIncompatible, d, command, g.File)
	default:
		return fmt.Errorf("the %s %w:\n%s"+
			"run `%s` to record it in %s", g.What, errUnrecorded, d, command, g.File)
	}
}

// record writes the baseline. Under the freeze it needs the committed one,
// so that deleting the file is no way around the refusal. Only a surface that
// the main branch has no baseline of either is new, and gets its first one.
func (g Guard) record(root, version string, freeze Freeze) error {
	if freeze.Frozen {
		d, err := g.compare(root)
		if errors.Is(err, fs.ErrNotExist) {
			trusted, commit, trustedErr := trustedBaseline(root, g.File)
			if trustedErr != nil {
				return fmt.Errorf("version %s is frozen, and %s has %w", version, g.File, trustedErr)
			}
			if trusted == nil {
				if err := checkKept(root, version, commit, freeze); err != nil {
					return err
				}
				return g.write(root)
			}
		}
		if err != nil {
			return fmt.Errorf("version %s is frozen, and the baseline cannot be compared: %w", version, err)
		}
		if err := g.checkFrozen(root, version, freeze, d); err != nil {
			return err
		}
	}
	return g.write(root)
}

func (g Guard) write(root string) error {
	if g.before != nil {
		if err := g.before(root); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(root, g.File), g.Current, 0o600)
}

// checkFrozen refuses an incompatible change from the committed baseline,
// which is the difference d, or from the trusted one. It also refuses a tree
// that lacks another baseline of the main branch: see checkKept.
func (g Guard) checkFrozen(root, version string, freeze Freeze, d Difference) error {
	if d.Incompatible() {
		return g.refusal(d, g.File, version, freeze)
	}
	trusted, commit, err := trustedBaseline(root, g.File)
	if err != nil {
		return fmt.Errorf("version %s is frozen, and %s has %w", version, g.File, err)
	}
	if err := checkKept(root, version, commit, freeze); err != nil {
		return err
	}
	if trusted == nil {
		return nil // a new surface
	}
	from := fmt.Sprintf("%s at commit %s of the main branch", g.File, commit)
	d, err = g.Compare(trusted)
	if err != nil {
		return fmt.Errorf("%s: %w", from, err)
	}
	if d.Incompatible() {
		return g.refusal(d, from, version, freeze)
	}
	return nil
}

// checkKept refuses a tree that lacks a baseline of the main branch, which is
// at commit. A baseline with another name looks like a new surface and is
// compared with nothing, so under the freeze every baseline keeps its name.
func checkKept(root, version, commit string, freeze Freeze) error {
	out, err := git(root, append([]string{"ls-tree", "-r", "-z", "--name-only", commit, "--"}, baselineDirs...)...)
	if err != nil {
		return fmt.Errorf("list the baselines: %w: %w\n%s", errNoTrustedBase, err, fetchTrusted)
	}
	var errs []error
	for file := range strings.SplitSeq(string(out), "\x00") {
		// The recorded data of the releases has CheckUpgradeUnchanged.
		if file == "" || file == ListFile || file == ProtoSumFile || strings.HasPrefix(file, UpgradeDir+"/") {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, file)); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("version %s is frozen, and %w:\n%w\n"+
		"restore it from commit %s: a baseline can be renamed or removed only from version %s on",
		version, errBaselineGone, errors.Join(errs...), commit, freeze.Next)
}

func (g Guard) refusal(d Difference, from, version string, freeze Freeze) error {
	return fmt.Errorf("the %s %w from %s, and version %s is frozen:\n%s"+
		"undo it: %s can record it only from version %s on",
		g.What, errIncompatible, from, version, d, g.File, freeze.Next)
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
		return nil, errUnendedLine
	}
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if symbolOf(line) == "" || kindOf(line) == "" {
			return nil, fmt.Errorf("line %d %w", i+1, errMalformedLine)
		}
	}
	return lines, nil
}
