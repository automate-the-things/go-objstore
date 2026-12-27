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
	"slices"
	"strings"
)

// Each line of a Go API list starts with the symbol it describes and a word
// for its kind:
//
//	import/path.Name kind ...
//	import/path.Type.Member kind ...
const (
	kindInterface       = "interface"
	kindInterfaceMethod = "interface-method"
)

// APIDiff is the difference between two Go API lists.
type APIDiff struct {
	// Removed holds the lines that are gone. A changed symbol has its old
	// line here and its new line in Changed.
	Removed []string
	// Changed holds the new lines of symbols whose old line is in Removed.
	Changed []string
	// InterfaceMethods holds the methods added to an interface that was in
	// the old list: a type outside this module that implements the interface
	// stops compiling.
	InterfaceMethods []string
	// Added holds every other new line.
	Added []string
}

// Incompatible reports whether the difference can break a user of the API.
func (d APIDiff) Incompatible() bool {
	return len(d.Removed)+len(d.Changed)+len(d.InterfaceMethods) > 0
}

// Empty reports whether the two lists are equal.
func (d APIDiff) Empty() bool { return !d.Incompatible() && len(d.Added) == 0 }

// String lists the lines of the difference, one per line.
func (d APIDiff) String() string {
	var b strings.Builder
	for _, part := range []struct {
		mark  string
		lines []string
	}{
		{"- removed or changed:      ", d.Removed},
		{"+ changed to:              ", d.Changed},
		{"+ interface method added:  ", d.InterfaceMethods},
		{"+ added (compatible):      ", d.Added},
	} {
		for _, line := range part.lines {
			b.WriteString(part.mark + line + "\n")
		}
	}
	return b.String()
}

// checkGoAPI returns an error that names every difference between the
// committed list and the current one, and the command that records it.
func checkGoAPI(committed, current []string) error {
	return checkBaseline("exported Go API", GoAPIFile, CompareGoAPI(committed, current))
}

// checkBaseline returns an error for a difference between the surface what
// and its baseline in file.
func checkBaseline(what, file string, d interface {
	fmt.Stringer
	Empty() bool
	Incompatible() bool
},
) error {
	switch {
	case d.Empty():
		return nil
	case d.Incompatible():
		return fmt.Errorf("the %s has an incompatible change:\n%s"+
			"undo it or, if it is intended, run `make surface-update` to record it in %s", what, d, file)
	default:
		return fmt.Errorf("the %s has a compatible addition that is not recorded:\n%s"+
			"run `make surface-update` to record it in %s", what, d, file)
	}
}

// CompareGoAPI compares two Go API lists, each a set of lines.
func CompareGoAPI(old, current []string) APIDiff {
	oldLines, currentLines := lineSet(old), lineSet(current)
	var d APIDiff
	removed := map[string]bool{}
	for _, line := range old {
		if !currentLines[line] {
			d.Removed = append(d.Removed, line)
			removed[symbolOf(line)] = true
		}
	}
	oldInterfaces := map[string]bool{}
	for _, line := range old {
		if kindOf(line) == kindInterface {
			oldInterfaces[symbolOf(line)] = true
		}
	}
	for _, line := range current {
		symbol := symbolOf(line)
		switch {
		case oldLines[line]:
		case removed[symbol]:
			d.Changed = append(d.Changed, line)
		case kindOf(line) == kindInterfaceMethod && oldInterfaces[parentOf(symbol)]:
			d.InterfaceMethods = append(d.InterfaceMethods, line)
		default:
			d.Added = append(d.Added, line)
		}
	}
	for _, lines := range [][]string{d.Removed, d.Changed, d.InterfaceMethods, d.Added} {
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

// parentOf returns the type that has the member symbol.
func parentOf(symbol string) string {
	return symbol[:max(strings.LastIndexByte(symbol, '.'), 0)]
}
