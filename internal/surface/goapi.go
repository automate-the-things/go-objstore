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
	// Ended holds the field orders that no longer matter: the struct has an
	// unexported field now, so no other package can depend on the order.
	Ended []string
}

// Incompatible reports whether the difference can break a user of the surface.
func (d LineDiff) Incompatible() bool {
	return len(d.Removed)+len(d.Changed)+len(d.Required) > 0
}

// Empty reports whether the two lists are equal.
func (d LineDiff) Empty() bool { return !d.Incompatible() && len(d.Added)+len(d.Ended) == 0 }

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
		{"- ended (compatible):      ", d.Ended},
	} {
		for _, line := range part.lines {
			b.WriteString(part.mark + line + "\n")
		}
	}
	return b.String()
}

// CompareLines compares two lists, each a set of lines. A flag or an argument
// that is no longer required is a compatible change, and so is a new field
// between the others of a struct: a literal without field names stops
// compiling, which is no silent exchange of values.
func CompareLines(old, current []string) LineDiff {
	oldLines, currentLines := lineSet(old), lineSet(current)
	var d LineDiff
	orders := map[string][]string{}
	symbols := map[string]bool{}
	for _, line := range current {
		symbols[symbolOf(line)] = true
		if kindOf(line) == kindFieldOrder {
			orders[symbolOf(line)] = fieldOrder(line)
		}
	}
	removed := map[string]bool{}
	parents := map[string]bool{}
	for _, line := range old {
		symbol := symbolOf(line)
		parents[symbol] = true
		if currentLines[line] || currentLines[optional(line)] {
			continue
		}
		if kindOf(line) == kindFieldOrder && symbols[symbol] {
			order, listed := orders[symbol]
			if !listed {
				d.Ended = append(d.Ended, line)
				continue
			}
			if isSubsequence(fieldOrder(line), order) {
				continue // the new line is in Added
			}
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
	for _, lines := range [][]string{d.Removed, d.Changed, d.Required, d.Added, d.Ended} {
		slices.Sort(lines)
	}
	return d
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

// fieldOrder returns the fields that a line of the kind kindFieldOrder lists.
func fieldOrder(line string) []string {
	_, fields, _ := strings.Cut(line, " "+kindFieldOrder+" ")
	return strings.Split(fields, fieldSeparator)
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
