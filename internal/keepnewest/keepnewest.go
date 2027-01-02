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

// Package keepnewest selects the backup sets that a lifecycle policy with a
// keep-newest count keeps, and those that expire. docs/lifecycle/README.md
// states the rule. The package reads and removes nothing itself.
package keepnewest

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// CompleteName is the name of the marker object directly under a set. A set is
// complete when the listing holds it and another object of the set, so its writer
// stores it last. A marker that stands alone marks no backup.
const CompleteName = "_COMPLETE"

// Entry is one listed object.
type Entry struct {
	Key      string
	Modified time.Time
}

// Rule is a keep-newest policy. One whose N is not above zero is no rule: it
// has no sets.
type Rule struct {
	ID        string
	Prefix    string // empty, or ends in "/"
	N         int
	Retention time.Duration
}

// Set is the objects under one directory of a rule's prefix, at any depth.
type Set struct {
	RuleID   string
	Name     string
	Marker   string // the key of its marker, also when the listing has none
	Complete bool
	// Time is the newest modification time of the objects.
	Time time.Time
	// Objects starts with the marker of a complete set. The others follow in
	// the order of their keys.
	Objects []Entry
}

// SetOf returns the name of the set that key belongs to under prefix. It is
// false for a key outside the prefix, and for one directly under it.
func SetOf(prefix, key string) (name string, ok bool) {
	rest, under := strings.CutPrefix(key, prefix)
	if !under {
		return "", false
	}
	name, _, ok = strings.Cut(rest, "/")
	if !ok {
		return "", false
	}
	return name, true
}

// Holds reports whether key belongs to a set of any of rules. It looks at the
// key alone, so the answer also holds for an object that no listing showed.
func Holds(rules []Rule, key string) bool {
	return slices.ContainsFunc(rules, func(r Rule) bool {
		_, ok := SetOf(r.Prefix, key)
		return ok && r.N > 0
	})
}

// Overlap reports whether one of two prefixes contains or equals the other.
func Overlap(a, b string) bool {
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// Plan returns the sets that rules keep and those that expire at now. entries
// must be the complete listing. A set in neither result stays, since it is not
// older than the retention, or since its rule has fewer than N complete sets.
//
// kept holds the N newest complete sets of each rule, newest first, with every
// set that shares the time of the Nth. It holds fewer than N only when there
// are no more, and then nothing of that rule expires. expire is oldest first.
func Plan(entries []Entry, rules []Rule, now time.Time) (kept, expire []Set) {
	for _, rule := range rules {
		if rule.N <= 0 {
			continue
		}
		sets := setsOf(entries, rule)
		var complete []Set
		for i := range sets {
			if sets[i].Complete {
				complete = append(complete, sets[i])
			}
		}
		slices.SortFunc(complete, func(a, b Set) int {
			return cmp.Or(b.Time.Compare(a.Time), cmp.Compare(a.Name, b.Name))
		})
		if len(complete) < rule.N {
			kept = append(kept, complete...)
			continue
		}
		nth := complete[rule.N-1].Time
		for i := range complete {
			if !complete[i].Time.Before(nth) {
				kept = append(kept, complete[i])
			}
		}
		for i := range sets {
			keep := sets[i].Complete && !sets[i].Time.Before(nth)
			if !keep && now.Sub(sets[i].Time) > rule.Retention {
				expire = append(expire, sets[i])
			}
		}
	}
	return kept, expire
}

// setsOf groups entries into the sets of rule, oldest first.
func setsOf(entries []Entry, rule Rule) []Set {
	at := make(map[string]int)
	var sets []Set
	for _, entry := range entries {
		name, ok := SetOf(rule.Prefix, entry.Key)
		if !ok {
			continue
		}
		i, known := at[name]
		if !known {
			i = len(sets)
			at[name] = i
			sets = append(sets, Set{RuleID: rule.ID, Name: name, Marker: marker(rule.Prefix, name), Time: entry.Modified})
		}
		set := &sets[i]
		set.Objects = append(set.Objects, entry)
		if entry.Modified.After(set.Time) {
			set.Time = entry.Modified
		}
	}
	for i := range sets {
		first := sets[i].Marker
		slices.SortFunc(sets[i].Objects, func(a, b Entry) int {
			switch {
			case a.Key == b.Key:
				return 0
			case a.Key == first:
				return -1
			case b.Key == first:
				return 1
			}
			return cmp.Compare(a.Key, b.Key)
		})
		sets[i].Complete = len(sets[i].Objects) > 1 && sets[i].Objects[0].Key == first
	}
	slices.SortFunc(sets, func(a, b Set) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.Name, b.Name))
	})
	return sets
}

// marker is the key of the marker of a set.
func marker(prefix, name string) string {
	return prefix + name + "/" + CompleteName
}
