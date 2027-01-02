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

package keepnewest

import (
	"slices"
	"testing"
	"time"
)

const day = 24 * time.Hour

var now = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

// entry is an object that is age old.
func entry(key string, age time.Duration) Entry {
	return Entry{Key: key, Modified: now.Add(-age)}
}

// complete is a set below "b/" with a marker, whose objects are all age old.
func complete(name string, age time.Duration) []Entry {
	return append(stopped(name, age), entry("b/"+name+"/_COMPLETE", age))
}

// stopped is a set below "b/" without a marker.
func stopped(name string, age time.Duration) []Entry {
	return []Entry{entry("b/"+name+"/data", age), entry("b/"+name+"/sub/deep", age)}
}

// keep is a rule on "b/" that keeps n sets and expires after five days.
func keep(n int) []Rule {
	return []Rule{{ID: "r", Prefix: "b/", N: n, Retention: 5 * day}}
}

func names(sets []Set) []string {
	got := []string{}
	for _, set := range sets {
		got = append(got, set.Name)
	}
	return got
}

// check runs Plan and compares the names it returns, in order.
func check(t *testing.T, entries []Entry, rules []Rule, wantKept, wantExpire []string) (kept, expire []Set) {
	t.Helper()
	kept, expire = Plan(entries, rules, now)
	if got := names(kept); !slices.Equal(got, wantKept) {
		t.Errorf("kept %q, want %q", got, wantKept)
	}
	if got := names(expire); !slices.Equal(got, wantExpire) {
		t.Errorf("expire %q, want %q", got, wantExpire)
	}
	return kept, expire
}

func TestSetOf(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, key, want string
		ok                      bool
	}{
		{"empty prefix", "", "run1/data", "run1", true},
		{"empty prefix, key at the top", "", "data", "", false},
		{"prefix", "b/", "b/run1/data", "run1", true},
		{"several levels deep", "b/", "b/run1/x/y/z", "run1", true},
		{"directly under the prefix", "b/", "b/data", "", false},
		{"outside the prefix", "b/", "c/run1/data", "", false},
		{"name that only starts like the prefix", "b/", "bb/run1/data", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := SetOf(tc.prefix, tc.key)
			if got != tc.want || ok != tc.ok {
				t.Errorf("SetOf(%q, %q) = %q, %v, want %q, %v", tc.prefix, tc.key, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestPlan_FewerThanN(t *testing.T) {
	t.Run("no complete set", func(t *testing.T) {
		check(t, slices.Concat(stopped("a", 9*day), stopped("b", 8*day)), keep(1), []string{}, []string{})
	})
	t.Run("N minus one", func(t *testing.T) {
		check(t, slices.Concat(complete("a", 9*day), stopped("old", 20*day)), keep(2), []string{"a"}, []string{})
	})
}

func TestPlan_ExactlyN(t *testing.T) {
	check(t, slices.Concat(complete("a", 9*day), complete("b", 8*day)), keep(2), []string{"b", "a"}, []string{})
}

func TestPlan_MoreThanN(t *testing.T) {
	entries := slices.Concat(complete("z", 9*day), complete("a", 7*day), complete("y", 8*day), complete("b", 6*day))
	check(t, entries, keep(2), []string{"b", "a"}, []string{"z", "y"})
}

func TestPlan_EqualTimesAtBoundary(t *testing.T) {
	entries := slices.Concat(complete("a", 7*day), complete("b", 7*day), complete("c", 8*day))
	check(t, entries, keep(1), []string{"a", "b"}, []string{"c"})
}

func TestPlan_IncompleteNotCounted(t *testing.T) {
	entries := slices.Concat(stopped("new", day), complete("a", 7*day), complete("b", 8*day), complete("c", 9*day))
	check(t, entries, keep(2), []string{"a", "b"}, []string{"c"})
}

func TestPlan_OldIncompleteExpiresOnlyWithNComplete(t *testing.T) {
	entries := slices.Concat(stopped("s", 6*day), complete("a", 7*day))
	check(t, entries, keep(1), []string{"a"}, []string{"s"})
	check(t, entries, keep(2), []string{"a"}, []string{})
}

func TestPlan_YoungIncompleteStays(t *testing.T) {
	// A set as old as the retention is not older than it.
	entries := slices.Concat(stopped("s", 5*day), complete("a", 7*day))
	check(t, entries, keep(1), []string{"a"}, []string{})
}

func TestPlan_SetWithinRetentionStays(t *testing.T) {
	entries := slices.Concat(complete("a", day), complete("b", 2*day), complete("c", 6*day))
	check(t, entries, keep(1), []string{"a"}, []string{"c"})
}

func TestPlan_SetTimeIsNewestObject(t *testing.T) {
	young := append(complete("b", 9*day), entry("b/b/late", 2*day))
	kept, _ := check(t, slices.Concat(complete("a", day), young), keep(1), []string{"a"}, []string{})
	if want := now.Add(-day); !kept[0].Time.Equal(want) {
		t.Errorf("time of the kept set is %v, want %v", kept[0].Time, want)
	}
	old := append(complete("b", 9*day), entry("b/b/late", 6*day))
	_, expire := check(t, slices.Concat(complete("a", day), old), keep(1), []string{"a"}, []string{"b"})
	if want := now.Add(-6 * day); !expire[0].Time.Equal(want) {
		t.Errorf("time of the expired set is %v, want %v", expire[0].Time, want)
	}
}

func TestPlan_MarkerFirst(t *testing.T) {
	old := []Entry{
		entry("b/old/z", 9*day), entry("b/old/_COMPLETE", 9*day),
		entry("b/old/Z", 9*day), entry("b/old/a/deep", 9*day),
	}
	_, expire := check(t, append(old, complete("new", day)...), keep(1), []string{"new"}, []string{"old"})
	var got []string
	for _, object := range expire[0].Objects {
		got = append(got, object.Key)
	}
	want := []string{"b/old/_COMPLETE", "b/old/Z", "b/old/a/deep", "b/old/z"}
	if !slices.Equal(got, want) {
		t.Errorf("objects %q, want %q", got, want)
	}
	if !expire[0].Complete || expire[0].RuleID != "r" {
		t.Errorf("set is %+v, want a complete set of rule r", expire[0])
	}
}

func TestPlan_MarkerOnlyDirectlyUnderSet(t *testing.T) {
	entries := slices.Concat(complete("a", 7*day), stopped("deep", day), stopped("lower", day),
		[]Entry{entry("b/deep/sub/_COMPLETE", day), entry("b/lower/_complete", day)})
	check(t, entries, keep(1), []string{"a"}, []string{})
}

func TestPlan_KeysOutsideSetsIgnored(t *testing.T) {
	entries := slices.Concat(complete("a", 7*day), complete("b", 8*day),
		[]Entry{entry("b/_COMPLETE", day), entry("b/file", 20*day), entry("c/run/_COMPLETE", day), entry("top", 20*day)})
	kept, expire := check(t, entries, keep(1), []string{"a"}, []string{"b"})
	for _, set := range slices.Concat(kept, expire) {
		if len(set.Objects) != 3 {
			t.Errorf("set %q has the objects %v, want its own three", set.Name, set.Objects)
		}
	}
}

func TestPlan_ZeroIsNoRule(t *testing.T) {
	check(t, slices.Concat(complete("a", 7*day), complete("b", 8*day)), keep(0), []string{}, []string{})
}

func TestPlan_RulesApart(t *testing.T) {
	entries := []Entry{
		entry("x/1/a", 9*day), entry("x/1/_COMPLETE", 9*day), entry("x/2/a", 8*day), entry("x/2/_COMPLETE", 8*day),
		entry("y/3/a", 7*day), entry("y/3/_COMPLETE", 7*day), entry("y/4/a", 6*day), entry("y/4/_COMPLETE", 6*day),
	}
	rules := []Rule{
		{ID: "x", Prefix: "x/", N: 1, Retention: day},
		{ID: "y", Prefix: "y/", N: 2, Retention: day},
	}
	kept, _ := check(t, entries, rules, []string{"2", "4", "3"}, []string{"1"})
	if kept[0].RuleID != "x" || kept[1].RuleID != "y" {
		t.Errorf("kept sets are of the rules %q and %q, want x and y", kept[0].RuleID, kept[1].RuleID)
	}
}

// TestPlan_MarkerAloneIsNoBackup: a marker without any other object is not one of
// the N, so it expires no set that has data.
func TestPlan_MarkerAloneIsNoBackup(t *testing.T) {
	entries := append(complete("data", 9*day), entry("b/empty/_COMPLETE", 7*day))
	check(t, entries, keep(1), []string{"data"}, []string{"empty"})
}

func TestHolds(t *testing.T) {
	rules := []Rule{{Prefix: "b/", N: 1}, {Prefix: "c/", N: 2}, {Prefix: "zero/", N: 0}}
	for key, want := range map[string]bool{
		"b/run/data": true, "c/run/x/y": true, "b/data": false, "a/run/data": false, "zero/run/data": false,
	} {
		if got := Holds(rules, key); got != want {
			t.Errorf("Holds(%q) = %v, want %v", key, got, want)
		}
	}
	if Holds(nil, "b/run/data") {
		t.Error("no rule holds a key, want false")
	}
}

func TestOverlap(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"b/", "b/", true}, {"b/", "b/c/", true}, {"", "b/", true}, {"", "", true},
		{"b/", "c/", false}, {"b/", "bb/", false},
	} {
		if got := Overlap(tc.a, tc.b); got != tc.want {
			t.Errorf("Overlap(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := Overlap(tc.b, tc.a); got != tc.want {
			t.Errorf("Overlap(%q, %q) = %v, want %v", tc.b, tc.a, got, tc.want)
		}
	}
}
