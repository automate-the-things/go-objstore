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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
)

// sameData is the difference between two JSON texts of the same value.
const sameData = "another text for the same data"

// OutputGuard is a guard whose baseline is the output that a command prints
// for fixed data. A file with the extension .json is compared as JSON: a new
// member of an object is an addition, and every value of the baseline must
// stay. In any other file every line must stay, in the same order.
func OutputGuard(what, file string, current []byte) (Guard, error) {
	g := Guard{What: what, File: file, Current: current}
	if path.Ext(file) != ".json" {
		g.Compare = func(committed []byte) (Difference, error) {
			return compareText(string(committed), string(current)), nil
		}
		return g, nil
	}
	now, err := decodeOutput(current)
	if err != nil {
		return Guard{}, fmt.Errorf("the %s: %w", what, err)
	}
	g.Compare = func(committed []byte) (Difference, error) {
		old, err := decodeOutput(committed)
		if err != nil {
			return nil, err
		}
		var d LineDiff
		compareJSON(&d, "$", old, now)
		if d.Empty() && !bytes.Equal(committed, current) {
			d.Added = []string{sameData}
		}
		return d, nil
	}
	return g, nil
}

// decodeOutput decodes the one JSON value in data. A number keeps its text.
func decodeOutput(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errTrailingData
	}
	return value, nil
}

// compareJSON adds the differences between two values at the path at.
func compareJSON(d *LineDiff, at string, old, current any) {
	switch was := old.(type) {
	case map[string]any:
		now, ok := current.(map[string]any)
		if !ok {
			break
		}
		for _, name := range slices.Sorted(maps.Keys(was)) {
			member := at + "." + name
			if value, ok := now[name]; ok {
				compareJSON(d, member, was[name], value)
			} else {
				d.Removed = append(d.Removed, jsonLine(member, was[name]))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(now)) {
			if _, ok := was[name]; !ok {
				d.Added = append(d.Added, jsonLine(at+"."+name, now[name]))
			}
		}
		return
	case []any:
		now, ok := current.([]any)
		if !ok || len(now) != len(was) {
			break // the data is fixed, so its number of elements is too
		}
		for i := range was {
			compareJSON(d, fmt.Sprintf("%s[%d]", at, i), was[i], now[i])
		}
		return
	default:
		switch current.(type) {
		case map[string]any, []any:
		default:
			if old == current {
				return
			}
		}
	}
	d.Removed = append(d.Removed, jsonLine(at, old))
	d.Changed = append(d.Changed, jsonLine(at, current))
}

func jsonLine(at string, value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%s = %v", at, value)
	}
	return at + " = " + string(text)
}

// compareText compares two texts line by line.
func compareText(old, current string) LineDiff {
	was, now := strings.Split(old, "\n"), strings.Split(current, "\n")
	d := LineDiff{Removed: linesWithout(was, now), Added: linesWithout(now, was)}
	if len(d.Removed) == 0 && !isSubsequence(was, now) {
		d.Changed = []string{"the order of the lines"}
	}
	return d
}

// linesWithout returns the lines without those of other. A line that is there
// twice needs two in other.
func linesWithout(lines, other []string) []string {
	count := map[string]int{}
	for _, line := range other {
		count[line]++
	}
	var rest []string
	for _, line := range lines {
		if count[line] == 0 {
			rest = append(rest, line)
			continue
		}
		count[line]--
	}
	return rest
}
