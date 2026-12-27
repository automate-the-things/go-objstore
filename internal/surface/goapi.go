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
	"maps"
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
// that is no longer required is a compatible change. The fields of a struct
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
		if currentLines[line] || currentLines[optional(line)] {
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

// targetMark ends a line that only some release targets have:
//
//	import/path.Name kind ... // linux/amd64, linux/arm64
//
// No line ends like this by itself: a text in a line is in quotes.
var targetMark = regexp.MustCompile(` // ([a-z0-9]+/[a-z0-9]+(?:, [a-z0-9]+/[a-z0-9]+)*)$`)

const targetSeparator = ", "

// markTargets joins the lists of the targets, given in the same order, to one
// sorted list. A line that all targets have is in it once, without a mark.
func markTargets(targets []string, lists [][]string) []string {
	having := map[string][]string{}
	for i, list := range lists {
		for _, line := range list {
			having[line] = append(having[line], targets[i])
		}
	}
	var lines []string
	for line, some := range having {
		if len(some) < len(targets) {
			line += " // " + strings.Join(some, targetSeparator)
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return lines
}

// linesOf returns the lines of a marked list that the target has.
func linesOf(target string, marked []string) []string {
	var lines []string
	for _, line := range marked {
		m := targetMark.FindStringSubmatchIndex(line)
		if m == nil {
			lines = append(lines, line)
		} else if slices.Contains(strings.Split(line[m[2]:m[3]], targetSeparator), target) {
			lines = append(lines, line[:m[0]])
		}
	}
	return lines
}

// compareTargets compares two marked lists target by target, so a symbol that
// one target loses is an incompatible change and one that it gains is not. A
// target that only a mark in the old list names is compared too.
func compareTargets(old, current []string) LineDiff {
	all := lineSet(releaseTargets)
	for _, line := range old {
		if m := targetMark.FindStringSubmatch(line); m != nil {
			maps.Copy(all, lineSet(strings.Split(m[1], targetSeparator)))
		}
	}
	targets := slices.Sorted(maps.Keys(all))
	var removed, changed, required, added [][]string
	for _, target := range targets {
		d := CompareLines(linesOf(target, old), linesOf(target, current))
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
