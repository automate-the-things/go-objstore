package prune

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"

	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// PolicyLister is a store that can list the lifecycle policies of its server.
// When the store that a Pruner is opened on is one, each run first checks that
// no such policy deletes or archives objects of the repository. The check is
// not made on any other store.
type PolicyLister interface {
	// GetPolicies returns the policies whose prefix is prefix, or every policy
	// when prefix is empty, as objstore.Client does.
	GetPolicies(ctx context.Context, prefix string) ([]*objstore.LifecyclePolicy, error)
}

var _ PolicyLister = (*store.SDK)(nil)

// CheckServerPolicies fails with ErrServerPolicy, and names the policies, when a
// server policy that deletes or archives applies to a name of the repository
// under prefix in st: its config or a name in one of the directories of its
// layout. A policy applies to every name that begins with its prefix, so one with
// a shorter prefix counts, and so does one for a part of a directory. A policy for
// other names under prefix does not count, nor does one in a directory of the
// layout with a prefix that begins no name there, such as packs/zz/. It fails with
// ErrRepository when the policies cannot be read, and checks nothing when st is not
// a PolicyLister.
func CheckServerPolicies(ctx context.Context, st store.Store, prefix string) error {
	const op = "check server policies"
	layout := repo.NewLayout(prefix)
	l, ok := st.(PolicyLister)
	if !ok {
		return nil
	}
	policies, err := l.GetPolicies(ctx, "")
	if err != nil {
		return fromRepo(op, err)
	}
	var found []string
	for _, p := range policies {
		if p == nil || !covers(p.Prefix, layout) {
			continue
		}
		switch action := strings.ToLower(p.Action); action {
		case "delete", "archive":
			found = append(found, fmt.Sprintf("%q (%s, prefix %q)", p.ID, action, p.Prefix))
		}
	}
	if len(found) == 0 {
		return nil
	}
	slices.Sort(found)
	return newError(op, strings.Join(found, ", "), ErrServerPolicy, nil)
}

// covers reports whether a policy for the names that begin with prefix applies to
// a name that a repository with layout l can write.
func covers(prefix string, l repo.Layout) bool {
	if strings.HasPrefix(l.Config(), prefix) {
		return true
	}
	for _, k := range []repo.Kind{repo.KindKey, repo.KindPack, repo.KindIndex, repo.KindSnapshot, repo.KindMark} {
		if strings.HasPrefix(l.Dir(k), prefix) || beginsName(prefix, l, k) {
			return true
		}
	}
	return false
}

// beginsName reports whether prefix, which goes on below the directory of kind k,
// begins the name of an object of that kind. The layout is the only judge: a part
// of the path in prefix is the start of the ID, or all of it, so beginsName fills
// up each part to an ID and compares prefix with the name that l gives it.
func beginsName(prefix string, l repo.Layout, k repo.Kind) bool {
	rest, ok := strings.CutPrefix(prefix, l.Dir(k))
	if !ok {
		return false
	}
	fill := seal.ID{}.String()
	for part := range strings.SplitSeq(rest, "/") {
		if len(part) > len(fill) {
			continue
		}
		id, err := seal.ParseID(part + fill[len(part):])
		if err == nil && strings.HasPrefix(l.Name(k, id), prefix) {
			return true
		}
	}
	return false
}

// Policy says which snapshots to keep. It applies to each group of snapshots
// with the same host and root on its own: within a group, a snapshot is kept
// when any rule keeps it, and every other snapshot is forgotten. Times are the
// ones sealed inside the manifests, in UTC.
type Policy struct {
	// Last keeps the newest Last snapshots.
	Last int
	// Within keeps every snapshot taken within Within before the run.
	Within time.Duration
	// Daily, Weekly, Monthly and Yearly keep the newest snapshot of each of
	// that many most recent days, ISO weeks, months and years that hold a
	// snapshot.
	Daily, Weekly, Monthly, Yearly int
}

func (p Policy) validate() error {
	if p.Last < 0 || p.Within < 0 || p.Daily < 0 || p.Weekly < 0 || p.Monthly < 0 || p.Yearly < 0 {
		return newError("check policy", "", ErrInvalidOptions, nil)
	}
	return nil
}

// dated is a snapshot and the time its manifest records.
type dated struct {
	id    seal.ID
	time  time.Time
	group source
}

// source is what snapshots are grouped by: the host and the directory backed
// up. The policy applies to each group on its own.
type source struct {
	host, root string
}

// Group is one host's snapshots of one directory and what the policy did
// with them.
type Group struct {
	// Host and Root are the host and the directory the snapshots hold.
	Host, Root string
	// Kept and Forgotten are the group's snapshots the policy kept and
	// forgot.
	Kept, Forgotten []seal.ID
}

// String names the group as host:root.
func (g Group) String() string {
	return g.Host + ":" + g.Root
}

// keepGroups applies the policy to each group of snapshots with the same
// host and root independently, so one source's snapshots never take the
// place of another's. It returns the groups ordered by host and root, each
// listing its snapshots in the order given.
func (p Policy) keepGroups(snaps []dated, now time.Time) []Group {
	bySource := make(map[source][]dated)
	for _, s := range snaps {
		bySource[s.group] = append(bySource[s.group], s)
	}
	keys := slices.SortedFunc(maps.Keys(bySource), func(a, b source) int {
		return cmp.Or(strings.Compare(a.host, b.host), strings.Compare(a.root, b.root))
	})
	groups := make([]Group, 0, len(keys))
	for _, k := range keys {
		in := bySource[k]
		kept := p.keep(in, now)
		g := Group{Host: k.host, Root: k.root}
		for _, s := range in {
			if kept[s.id] {
				g.Kept = append(g.Kept, s.id)
			} else {
				g.Forgotten = append(g.Forgotten, s.id)
			}
		}
		groups = append(groups, g)
	}
	return groups
}

// keep returns the snapshots of one group p keeps at now.
func (p Policy) keep(snaps []dated, now time.Time) map[seal.ID]bool {
	snaps = slices.Clone(snaps)
	slices.SortFunc(snaps, func(a, b dated) int {
		if c := b.time.Compare(a.time); c != 0 {
			return c
		}
		return bytes.Compare(a.id[:], b.id[:])
	})
	kept := make(map[seal.ID]bool)
	for i, s := range snaps {
		if i < p.Last || (p.Within > 0 && !s.time.Before(now.Add(-p.Within))) {
			kept[s.id] = true
		}
	}
	periods := []struct {
		n   int
		key func(time.Time) int
	}{
		{p.Daily, func(t time.Time) int { return t.Year()*1000 + t.YearDay() }},
		{p.Weekly, func(t time.Time) int { y, w := t.ISOWeek(); return y*100 + w }},
		{p.Monthly, func(t time.Time) int { return t.Year()*100 + int(t.Month()) }},
		{p.Yearly, func(t time.Time) int { return t.Year() }},
	}
	for _, per := range periods {
		seen := 0
		last := 0
		for _, s := range snaps {
			if seen == per.n {
				break
			}
			if k := per.key(s.time.UTC()); seen == 0 || k != last {
				kept[s.id] = true
				seen++
				last = k
			}
		}
	}
	return kept
}
