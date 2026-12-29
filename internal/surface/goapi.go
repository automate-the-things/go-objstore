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
	"regexp"
	"slices"
	"strings"
)

// Each line of a baseline that is a list starts with the symbol it describes
// and a word for its kind. The part of a symbol after its last dot is a
// member of the part before it:
//
//	import/path.Name kind ...
//	import/path.Type.Member kind ...
const (
	kindInterface       = "interface"
	kindInterfaceMethod = "interface-method"

	// kindFieldOrder lists the fields of a struct in their order.
	kindFieldOrder = "field-order"
	fieldSeparator = ", "

	// requiredPrefix starts the kind of a flag or an argument that a caller
	// must give.
	requiredPrefix = "required-"
)

// LineDiff is the difference between two lists of lines.
type LineDiff struct {
	// Removed holds the lines that are gone. A changed symbol has its old
	// line here and its new line in Changed.
	Removed []string
	// Changed holds the new lines of symbols whose old line is in Removed.
	Changed []string
	// Required holds what every user of an existing symbol must now have: a
	// method added to an interface, which stops a type outside this module
	// that implements it from compiling, or a new required flag or argument.
	Required []string
	// Added holds every other new line.
	Added []string
}

// Incompatible reports whether the difference can break a user of the surface.
func (d LineDiff) Incompatible() bool {
	return len(d.Removed)+len(d.Changed)+len(d.Required) > 0
}

// Empty reports whether the two lists are equal.
func (d LineDiff) Empty() bool { return !d.Incompatible() && len(d.Added) == 0 }

// String lists the lines of the difference, one per line.
func (d LineDiff) String() string {
	var b strings.Builder
	for _, part := range []struct {
		mark  string
		lines []string
	}{
		{"- removed or changed:      ", d.Removed},
		{"+ changed to:              ", d.Changed},
		{"+ added and required:      ", d.Required},
		{"+ added (compatible):      ", d.Added},
	} {
		for _, line := range part.lines {
			b.WriteString(part.mark + line + "\n")
		}
	}
	return b.String()
}

// CompareLines compares two lists, each a set of lines. A flag or an argument
// that is no longer required is a compatible change, and so is a range of
// runtime versions that holds every version of the old one. The fields of a struct
// with only exported fields are one line, so any change to their number or
// order is incompatible: a literal without field names would stop compiling.
func CompareLines(old, current []string) LineDiff {
	oldLines, currentLines := lineSet(old), lineSet(current)
	var d LineDiff
	removed := map[string]bool{}
	parents := map[string]bool{}
	for _, line := range old {
		symbol := symbolOf(line)
		parents[symbol] = true
		if currentLines[line] || currentLines[optional(line)] || widerRuntime(line, current) {
			continue
		}
		d.Removed = append(d.Removed, line)
		removed[symbol] = true
	}
	for _, line := range current {
		symbol := symbolOf(line)
		switch {
		case oldLines[line]:
		case removed[symbol]:
			d.Changed = append(d.Changed, line)
		case isRequired(kindOf(line)) && parents[parentOf(symbol)]:
			d.Required = append(d.Required, line)
		default:
			d.Added = append(d.Added, line)
		}
	}
	for _, lines := range [][]string{d.Removed, d.Changed, d.Required, d.Added} {
		slices.Sort(lines)
	}
	return d
}

// targetMark ends a line that only some targets have. It names the platforms
// that have it, the builds, or the builds of some platforms:
//
//	import/path.Name kind ... // linux/amd64, linux/arm64
//	import/path.Name kind ... // with awss3, all-backends
//	import/path.Name kind ... // linux/amd64 with awss3; windows/amd64 with glacier
//
// No line ends like this by itself: a text in a line is in quotes.
var targetMark = regexp.MustCompile(` // ((?:[a-z0-9]+/[a-z0-9]+|with [a-z0-9]).*)$`)

const (
	targetSeparator = ", "
	groupSeparator  = "; "
	buildsPrefix    = "with "
)

// markedLine is a line of a list with the targets that have it.
type markedLine struct {
	text   string
	groups []targetGroup
}

// targetGroup is a set of builds on a set of platforms. A nil set has all.
type targetGroup struct{ platforms, builds []string }

// parseMark splits the mark from a line.
func parseMark(line string) markedLine {
	m := targetMark.FindStringSubmatchIndex(line)
	if m == nil || strings.HasSuffix(line, `"`) {
		return markedLine{text: line, groups: []targetGroup{{}}}
	}
	parsed := markedLine{text: line[:m[0]]}
	for group := range strings.SplitSeq(line[m[2]:m[3]], groupSeparator) {
		var g targetGroup
		platforms, builds, _ := strings.Cut(group, buildsPrefix)
		if platforms = strings.TrimSpace(platforms); platforms != "" {
			g.platforms = strings.Split(platforms, targetSeparator)
		}
		if builds != "" {
			g.builds = strings.Split(builds, targetSeparator)
		}
		parsed.groups = append(parsed.groups, g)
	}
	return parsed
}

func (l markedLine) has(t target) bool {
	return slices.ContainsFunc(l.groups, func(g targetGroup) bool {
		return (g.platforms == nil || slices.Contains(g.platforms, t.platform)) &&
			(g.builds == nil || slices.Contains(g.builds, t.build))
	})
}

// markTargets joins the lists of the targets, given in the same order, to one
// sorted list. A line that all targets have is in it once, without a mark. The
// targets are those of targetsOf.
func markTargets(targets []target, lists [][]string) []string {
	having := map[string][]target{}
	for i, list := range lists {
		for _, line := range list {
			having[line] = append(having[line], targets[i])
		}
	}
	platforms, builds := platformsAndBuilds(targets)
	var lines []string
	for line, some := range having {
		if len(some) < len(targets) {
			line += " // " + markOf(some, len(platforms), len(builds))
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return lines
}

// platformsAndBuilds returns what the targets have, each once.
func platformsAndBuilds(targets []target) (platforms, builds []string) {
	for _, t := range targets {
		if !slices.Contains(platforms, t.platform) {
			platforms = append(platforms, t.platform)
		}
		if !slices.Contains(builds, t.build) {
			builds = append(builds, t.build)
		}
	}
	return platforms, builds
}

// markOf writes the targets that have a line, out of all platforms and builds.
// Platforms with the same builds are one group.
func markOf(some []target, allPlatforms, allBuilds int) string {
	var order []string
	group := map[string][]string{}
	platforms, _ := platformsAndBuilds(some)
	for _, platform := range platforms {
		var builds []string
		for _, t := range some {
			if t.platform == platform {
				builds = append(builds, t.build)
			}
		}
		text := ""
		if len(builds) < allBuilds {
			text = buildsPrefix + strings.Join(builds, targetSeparator)
		}
		if _, ok := group[text]; !ok {
			order = append(order, text)
		}
		group[text] = append(group[text], platform)
	}
	var groups []string
	for _, builds := range order {
		text := builds
		if having := group[builds]; len(having) < allPlatforms {
			text = strings.TrimSpace(strings.Join(having, targetSeparator) + " " + builds)
		}
		groups = append(groups, text)
	}
	return strings.Join(groups, groupSeparator)
}

// compareTargets compares two marked lists target by target, so a symbol that
// one target loses is an incompatible change and one that it gains is not. A
// platform or a build that only a mark in the old list names is compared too.
func compareTargets(old, current []string) LineDiff {
	oldLines, currentLines := parseMarks(old), parseMarks(current)
	platforms, builds := slices.Clone(releaseTargets), slices.Clone(goAPIBuilds)
	for _, line := range oldLines {
		for _, g := range line.groups {
			platforms = appendNew(platforms, g.platforms)
			builds = appendNew(builds, g.builds)
		}
	}
	slices.Sort(platforms)
	targets := targetsOf(platforms, builds)
	var removed, changed, required, added [][]string
	for _, t := range targets {
		d := CompareLines(linesOf(t, oldLines), linesOf(t, currentLines))
		removed = append(removed, d.Removed)
		changed = append(changed, d.Changed)
		required = append(required, d.Required)
		added = append(added, d.Added)
	}
	return LineDiff{
		Removed:  markTargets(targets, removed),
		Changed:  markTargets(targets, changed),
		Required: markTargets(targets, required),
		Added:    markTargets(targets, added),
	}
}

func parseMarks(lines []string) []markedLine {
	parsed := make([]markedLine, len(lines))
	for i, line := range lines {
		parsed[i] = parseMark(line)
	}
	return parsed
}

// linesOf returns the text of the lines that the target has.
func linesOf(t target, marked []markedLine) []string {
	var lines []string
	for _, line := range marked {
		if line.has(t) {
			lines = append(lines, line.text)
		}
	}
	return lines
}

// appendNew appends the names that list does not have.
func appendNew(list, names []string) []string {
	for _, name := range names {
		if !slices.Contains(list, name) {
			list = append(list, name)
		}
	}
	return list
}

func lineSet(lines []string) map[string]bool {
	set := make(map[string]bool, len(lines))
	for _, line := range lines {
		set[line] = true
	}
	return set
}

func symbolOf(line string) string {
	symbol, _, _ := strings.Cut(line, " ")
	return symbol
}

func kindOf(line string) string {
	_, rest, _ := strings.Cut(line, " ")
	kind, _, _ := strings.Cut(rest, " ")
	return kind
}

// isSubsequence reports whether all has the elements of part in the same
// order, with or without others between them.
func isSubsequence(part, all []string) bool {
	for _, element := range all {
		if len(part) > 0 && part[0] == element {
			part = part[1:]
		}
	}
	return len(part) == 0
}

func isRequired(kind string) bool {
	return kind == kindInterfaceMethod || strings.HasPrefix(kind, requiredPrefix)
}

// optional returns the line of a required flag or argument as it is once it
// is no longer required, and any other line unchanged.
func optional(line string) string {
	symbol, rest, _ := strings.Cut(line, " ")
	return symbol + " " + strings.TrimPrefix(rest, requiredPrefix)
}

// parentOf returns the symbol that has the member symbol.
func parentOf(symbol string) string {
	return symbol[:max(strings.LastIndexByte(symbol, '.'), 0)]
}
