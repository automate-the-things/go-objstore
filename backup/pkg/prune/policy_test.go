package prune

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

func TestPolicy(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	// Snapshots, newest first: two today, one yesterday, one last week, one
	// last month, one last year.
	times := []time.Time{
		now.Add(-1 * time.Hour),      // 0: Mon 26 Oct, ISO week 44
		now.Add(-2 * time.Hour),      // 1: Mon 26 Oct
		now.Add(-26 * time.Hour),     // 2: Sun 25 Oct, ISO week 43
		now.Add(-8 * 24 * time.Hour), // 3: Sun 18 Oct, ISO week 42
		now.AddDate(0, -1, 0),        // 4: 26 Sep
		now.AddDate(-1, 0, 0),        // 5: 26 Oct 2025
		now.AddDate(-1, 0, 0).Add(-2 * time.Hour),
	}
	snaps := make([]dated, len(times))
	for i, at := range times {
		snaps[i] = dated{id: seal.ID{byte(i + 1)}, time: at}
	}
	// Shuffle so the order kept does not depend on the order listed.
	slices.Reverse(snaps)
	for name, tc := range map[string]struct {
		pol  Policy
		want []int
	}{
		"none":    {Policy{}, nil},
		"last":    {Policy{Last: 3}, []int{0, 1, 2}},
		"all":     {Policy{Last: 100}, []int{0, 1, 2, 3, 4, 5, 6}},
		"within":  {Policy{Within: 26 * time.Hour}, []int{0, 1, 2}},
		"daily":   {Policy{Daily: 3}, []int{0, 2, 3}},
		"weekly":  {Policy{Weekly: 2}, []int{0, 2}},
		"weekly+": {Policy{Weekly: 4}, []int{0, 2, 3, 4}},
		"monthly": {Policy{Monthly: 2}, []int{0, 4}},
		"yearly":  {Policy{Yearly: 5}, []int{0, 5}},
		"union":   {Policy{Last: 1, Within: 90 * time.Minute, Weekly: 2, Yearly: 2}, []int{0, 2, 5}},
		"union2":  {Policy{Last: 2, Daily: 2, Monthly: 3}, []int{0, 1, 2, 4, 5}},
	} {
		t.Run(name, func(t *testing.T) {
			kept := tc.pol.keep(snaps, now)
			var got []int
			for i := range times {
				if kept[seal.ID{byte(i + 1)}] {
					got = append(got, i)
				}
			}
			if !slices.Equal(got, tc.want) || len(kept) != len(tc.want) {
				t.Fatalf("kept %v, want %v", got, tc.want)
			}
		})
	}
	if kept := (Policy{Last: 1}).keep(nil, now); len(kept) != 0 {
		t.Fatalf("kept %v of no snapshots", kept)
	}
	// Snapshots taken at the same time are ordered by ID.
	same := []dated{{id: seal.ID{2}, time: now}, {id: seal.ID{1}, time: now}}
	if kept := (Policy{Last: 1}).keep(same, now); !kept[seal.ID{1}] || len(kept) != 1 {
		t.Fatalf("kept %v of two at one time", kept)
	}
}

func TestPolicyGroups(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	// Two snapshots of each source on one day, listed newest source first.
	srcs := []source{{"h2", "/home"}, {"h1", "/srv"}, {"h1", "/home"}}
	var snaps []dated
	for i, src := range srcs {
		at := now.Add(-time.Duration(i+1) * time.Minute)
		snaps = append(snaps,
			dated{id: seal.ID{byte(2*i + 1)}, time: at.Add(-time.Hour), group: src},
			dated{id: seal.ID{byte(2*i + 2)}, time: at, group: src})
	}
	groups := Policy{Daily: 7, Weekly: 4, Monthly: 12}.keepGroups(snaps, now)
	want := []Group{
		{Host: "h1", Root: "/home", Kept: []seal.ID{{6}}, Forgotten: []seal.ID{{5}}},
		{Host: "h1", Root: "/srv", Kept: []seal.ID{{4}}, Forgotten: []seal.ID{{3}}},
		{Host: "h2", Root: "/home", Kept: []seal.ID{{2}}, Forgotten: []seal.ID{{1}}},
	}
	if len(groups) != len(want) {
		t.Fatalf("groups %+v", groups)
	}
	for i, g := range groups {
		if g.String() != want[i].String() || !slices.Equal(g.Kept, want[i].Kept) || !slices.Equal(g.Forgotten, want[i].Forgotten) {
			t.Fatalf("group %d = %+v, want %+v", i, g, want[i])
		}
	}
	if groups := (Policy{Last: 1}).keepGroups(nil, now); len(groups) != 0 {
		t.Fatalf("groups %+v of no snapshots", groups)
	}
}

func TestPolicyValidate(t *testing.T) {
	for _, pol := range []Policy{{Last: -1}, {Within: -1}, {Daily: -1}, {Weekly: -1}, {Monthly: -1}, {Yearly: -1}} {
		if err := pol.validate(); !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("%+v: validate = %v", pol, err)
		}
	}
	if err := (Policy{Last: 1}).validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

// TestServerPolicy runs prune on a server with lifecycle policies. One that
// deletes or archives under the repository's prefix stops the run, a dry run
// too, before it reads or changes anything, and the error names it.
func TestServerPolicy(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	fx.three(t)
	before := contents(fx.mem)
	safe := &objstore.LifecyclePolicy{ID: "logs", Prefix: "logs/", Action: "delete"}
	for name, tc := range map[string]struct {
		prefix, action string
		covers         bool
	}{
		"whole store":          {"", "delete", true},
		"parent":               {"backups/", "archive", true},
		"start of the name":    {"backups/si", "delete", true},
		"same without a slash": {prefix, "archive", true},
		"same":                 {prefix + "/", "delete", true},
		"part":                 {prefix + "/packs/", "archive", true},
		"upper case":           {prefix, "Delete", true},
		"sibling":              {prefix + "-old", "delete", false},
		"other":                {"photos/", "archive", false},
	} {
		t.Run(name, func(t *testing.T) {
			fx.st.policies = []*objstore.LifecyclePolicy{nil, safe, {ID: "expire-1", Prefix: tc.prefix, Action: tc.action}}
			reads := 0
			fx.st.fail = func(op, _ string) error {
				if op != "policies" {
					reads++
				}
				return nil
			}
			dry := Options{DryRun: true, Now: func() time.Time { return mark }}
			_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, dry)
			if !tc.covers {
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				return
			}
			for _, opts := range []Options{dry, {Now: dry.Now}} {
				_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, opts)
				e := assertPruneError(t, err, ErrServerPolicy)
				if !strings.Contains(e.Object, `"expire-1"`) || strings.Contains(e.Object, "logs") {
					t.Fatalf("error %v, want only the policy expire-1", e)
				}
			}
			if reads != 0 {
				t.Fatalf("%d store calls before the check", reads)
			}
		})
	}
	sameContents(t, before, contents(fx.mem))
}

// wrapped is a store that adds nothing to the one it embeds.
type wrapped struct {
	store.PruneStore
}

// TestServerPolicyBehindWrapper runs prune on a wrapper around a store on a server
// with a policy that deletes. The wrapper does not hide the policy from the check.
func TestServerPolicyBehindWrapper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newFixture(t)
	fx.three(t)
	fx.st.policies = []*objstore.LifecyclePolicy{{ID: "expire", Prefix: prefix, Action: "delete"}}
	pr, err := Open(ctx, wrapped{PruneStore: fx.st}, prefix, passphrase(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = pr.Close() }()
	before := contents(fx.mem)
	_, err = pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
	if e := assertPruneError(t, err, ErrServerPolicy); !strings.Contains(e.Object, `"expire"`) {
		t.Fatalf("error %v does not name the policy", e)
	}
	sameContents(t, before, contents(fx.mem))
}

// policied is a store on a server with lifecycle policies.
type policied struct {
	store.Store
	policies []*objstore.LifecyclePolicy
}

func (s policied) GetPolicies(context.Context, string) ([]*objstore.LifecyclePolicy, error) {
	return s.policies, nil
}

// TestServerPolicyNames checks policies against the names that a repository
// writes, at the root of the store and under a prefix. A policy for other names
// beside them does not count.
func TestServerPolicyNames(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("ab", seal.IDSize)
	for name, covered := range map[string]bool{
		"":           true,
		"p":          true,
		"pack":       true,
		"packs/":     true,
		"packs/ab":   true,
		"keys/":      true,
		"index/":     true,
		"snap":       true,
		"snapshots/": true,
		"marks/":     true,
		"conf":       true,
		"config":     true,
		"logs/":      false,
		"configs/":   false,
		"packs-old/": false,
		"/":          false,

		// A pack is in the directory of the first two digits of its ID.
		"packs/a":              true,
		"packs/ab/":            true,
		"packs/ab/a":           true,
		"packs/ab/ab":          true,
		"packs/ab/ab0":         true,
		"packs/ab/" + id:       true,
		"packs/zz/":            false,
		"packs/z":              false,
		"packs/AB/":            false,
		"packs/abc":            false,
		"packs//":              false,
		"packs/ab/b":           false,
		"packs/ab/cd":          false,
		"packs/ab/abz":         false,
		"packs/ab/ab/":         false,
		"packs/ab/" + id + "0": false,
		"packs/" + id:          false,

		// Every other ID is right in the directory of its kind.
		"keys/0":              true,
		"index/abc":           true,
		"index/" + id:         true,
		"snapshots/" + id[:9]: true,
		"marks/ff":            true,
		"keys/old":            false,
		"index/ab/":           false,
		"index/" + id + "0":   false,
		"snapshots/2026":      true,
		"snapshots/2026-":     false,
		"marks/tmp/":          false,
	} {
		for _, root := range []string{"", "backups/site"} {
			at := name
			if root != "" {
				at = root + "/" + name
			}
			t.Run(fmt.Sprintf("%q in %q", at, root), func(t *testing.T) {
				st := policied{Store: store.NewMemory(), policies: []*objstore.LifecyclePolicy{{ID: "expire", Prefix: at, Action: "delete"}}}
				err := CheckServerPolicies(context.Background(), st, root)
				if !covered {
					if err != nil {
						t.Fatalf("CheckServerPolicies: %v", err)
					}
					return
				}
				assertPruneError(t, err, ErrServerPolicy)
			})
		}
	}
}

// TestServerPolicyNotRead stops the run when the policies cannot be read.
func TestServerPolicyNotRead(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	fx.three(t)
	before := contents(fx.mem)
	fx.st.fail = failOn("policies", "")
	_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
	if e := assertPruneError(t, err, ErrRepository, errDown); e.Op != "check server policies" {
		t.Fatalf("op %q", e.Op)
	}
	sameContents(t, before, contents(fx.mem))
}
