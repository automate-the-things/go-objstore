// Package prune removes the snapshots a retention policy forgets, and the
// index entries and packs only they used, from a snapshot repository.
//
// Prune is the only code that can remove objects: it runs with a
// store.PruneStore, a privileged capability the backup and restore paths
// never hold. Removal is a mark and sweep that needs no lock. Each run records
// the packs no kept snapshot uses in a sealed mark; a backup reads every mark
// before it loads the index and neither reuses a marked pack nor writes one
// under a marked name. A later run removes a pack only when it is still
// unreferenced and the stored marks have named it for a full grace period,
// longer than any backup runs.
//
// A pack that the index names and the store does not hold goes the same way. The
// run marks it, so a backup stores its chunks again, and a run after the grace
// period drops its index entries, but not those of a chunk that a kept snapshot
// uses. A listing can leave out a pack that is there, so a pack is missing only when
// the store, asked for it, answers that it does not hold it.
//
// A backup stores the chunks of a marked pack again, so a chunk can have several
// copies. When a run merges the indexes it prefers the copy that no mark names,
// as a restore does, and it keeps one in a pack in which it has opened every
// chunk, when there is one. It stops before it changes anything when no copy of
// a chunk that a kept snapshot uses opens.
//
// A run also stops when the store holds no pack of a chunk that a kept snapshot
// uses, with one index entry for the chunk or several: an older snapshot can be
// the only one that still restores. It removes nothing then, and marks the
// missing packs. A listing is no proof that a pack is there, so the run asks the
// store for a pack of each such chunk before it replaces or removes anything. The last
// check covers only the copies that the indexes name after the run.
package prune

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/keyseam"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// DefaultGrace is the grace period when Options.Grace is zero.
const DefaultGrace = 24 * time.Hour

// Options tune a run.
type Options struct {
	// Grace is how long a pack must stay marked before it is removed. It must
	// exceed the longest backup. Zero means DefaultGrace.
	Grace time.Duration
	// DryRun reports what the run would remove and writes and removes
	// nothing.
	DryRun bool
	// Now returns the run's time. Nil means time.Now.
	Now func() time.Time
}

// Report says what a run removed, or with DryRun what it would remove.
type Report struct {
	// DryRun is set when nothing was written or removed.
	DryRun bool
	// Kept and Forgotten are the snapshots the policy kept and forgot.
	Kept, Forgotten []seal.ID
	// Groups are the same snapshots by host and root, ordered by host and
	// root; the policy is applied to each group on its own.
	Groups []Group
	// Index is the index object that replaces the Superseded ones. It is the
	// zero ID when the run wrote none, and always with DryRun, when
	// Superseded lists every index read. While prune cannot tell which copy of
	// a chunk is good, more index objects beside it name the other copies.
	Index      seal.ID
	Superseded []seal.ID
	// Marked counts the unreferenced packs the run marked and keeps for now.
	Marked int
	// Removed lists the packs removed, and RemovedBytes the bytes of the
	// chunks they held.
	Removed      []seal.ID
	RemovedBytes int64
	// Partial counts the kept packs that hold chunks no kept snapshot uses,
	// and UnusedBytes those chunks' bytes. Prune does not repack them.
	Partial     int
	UnusedBytes int64
	// Missing lists the packs that the indexes name and the store does not hold.
	// The run marks them. A pack that only the listing left out is not missing, nor
	// is one that the run could read after the store had denied it.
	Missing []seal.ID
	// Dropped counts the index entries dropped because their pack has been
	// missing for the grace period and no kept snapshot uses the chunk. A dry run
	// reads no pack, so it does not count those that only a read finds missing.
	Dropped int
}

// Pruner prunes one repository.
type Pruner struct {
	st store.PruneStore
	r  *repo.Repository
}

// Open opens the repository under prefix on st for pruning. Close the Pruner
// when done.
func Open(ctx context.Context, st store.PruneStore, prefix string, p keyseam.Provider) (*Pruner, error) {
	if st == nil {
		return nil, newError("open", "", ErrInvalidOptions, nil)
	}
	r, err := repo.Open(ctx, st, prefix, p)
	if err != nil {
		return nil, fromRepo("open", err)
	}
	return &Pruner{st: st, r: r}, nil
}

// Repository returns the repository the Pruner prunes. It cannot remove
// objects.
func (p *Pruner) Repository() *repo.Repository {
	return p.r
}

// Close closes the repository and destroys its keys.
func (p *Pruner) Close() error {
	return p.r.Close()
}

// run is the state of one prune run.
type run struct {
	p    *Pruner
	ctx  context.Context
	opts Options
	now  func() time.Time
	// start is when the run started.
	start time.Time
	rep   Report
	// marks are the marks read. since holds every pack they name, with the
	// latest time any of them gives it, which can only delay its removal.
	marks []seal.ID
	since map[seal.ID]time.Time
	// packs holds what the store has said of each pack so far. changed is set when an
	// answer changes what the run takes a pack for.
	packs   map[seal.ID]known
	changed bool
	// checked holds the packs read, by check. failed holds the error of each pack whose
	// last read failed.
	checked map[seal.ID]checked
	failed  map[seal.ID]error
	// indexes are the index objects read and entries every entry in them. byPack
	// holds the same entries by pack.
	indexes []seal.ID
	entries []repo.Entry
	byPack  map[seal.ID][]repo.Entry
	// live are the chunks that the kept snapshots use, and livePacks the packs that
	// hold a copy of one. removed are the packs that the run removes.
	live, livePacks, removed map[seal.ID]bool
}

// known is what the store has said of a pack.
type known struct {
	// listed is set when the listing named the pack.
	listed bool
	// asked is set when the run asked the store whether it holds the pack.
	asked bool
	// denied is set when the latest answer, to that question or to a read, is that
	// the store does not hold the pack.
	denied bool
	// back is set when the run read a pack that the listing left out or that the
	// store had denied.
	back bool
}

// stored reports whether the listing named the pack or a read found it.
func (k known) stored() bool {
	return k.listed || k.back
}

// missing reports whether the store answered that it does not hold the pack, or has
// not said yet that it does: not in the listing, to a question or to a read.
func (k known) missing() bool {
	return k.denied || (!k.stored() && !k.asked)
}

// Run forgets the snapshots pol does not keep and removes what only they
// used. Objects are removed in an order that leaves every kept snapshot
// restorable if the run stops part way: the new index is written first, then
// forgotten snapshots, superseded indexes, unreferenced packs and old marks
// are removed. Running again completes an interrupted run.
//
// A run, also a dry run, first fails with ErrServerPolicy if a server policy deletes or archives objects of the
// repository. A dry run fails with ErrNoGoodCopy when the store answers that it
// holds no pack of a chunk that a kept snapshot uses. Any other run then reads these
// packs, and uses one that a read finds. It fails with ErrNoGoodCopy, before it
// writes an index or removes anything, when the packs it reads show that no copy of
// such a chunk is left: a pack is missing, or the chunk does not open.
func (p *Pruner) Run(ctx context.Context, pol Policy, opts Options) (*Report, error) {
	if err := ctx.Err(); err != nil {
		return nil, newError("start", "", ErrCanceled, err)
	}
	if err := pol.validate(); err != nil {
		return nil, err
	}
	if opts.Grace < 0 {
		return nil, newError("check options", "", ErrInvalidOptions, nil)
	}
	if opts.Grace == 0 {
		opts.Grace = DefaultGrace
	}
	ru := &run{
		p: p, ctx: ctx, opts: opts, now: opts.Now,
		since:     map[seal.ID]time.Time{},
		packs:     map[seal.ID]known{},
		checked:   map[seal.ID]checked{},
		failed:    map[seal.ID]error{},
		byPack:    map[seal.ID][]repo.Entry{},
		live:      map[seal.ID]bool{},
		livePacks: map[seal.ID]bool{},
		removed:   map[seal.ID]bool{},
	}
	if ru.now == nil {
		ru.now = time.Now
	}
	ru.rep.DryRun = opts.DryRun
	if err := ru.run(pol); err != nil {
		return nil, err
	}
	return &ru.rep, nil
}

func (ru *run) run(pol Policy) error {
	r := ru.p.r
	if err := CheckServerPolicies(ru.ctx, ru.p.st, r.Layout().Prefix()); err != nil {
		return err
	}
	ru.start = ru.now().UTC()
	if err := ru.readMarks(); err != nil {
		return err
	}
	// Snapshots are listed before indexes and indexes before packs, so every
	// snapshot seen has its index listed and every index its packs.
	snapIDs, err := r.ListSnapshots(ru.ctx)
	if err != nil {
		return fromRepo("list snapshots", err)
	}
	if ru.indexes, err = r.ListIndexes(ru.ctx); err != nil {
		return fromRepo("list indexes", err)
	}
	packIDs, err := r.ListPacks(ru.ctx)
	if err != nil {
		return fromRepo("list packs", err)
	}
	for _, id := range packIDs {
		ru.packs[id] = known{listed: true}
	}

	snaps := make([]dated, 0, len(snapIDs))
	manifests := make(map[seal.ID]*repo.Snapshot, len(snapIDs))
	for _, id := range snapIDs {
		s, err := r.ReadSnapshot(ru.ctx, id)
		if err != nil {
			return fromRepo("read snapshot", err)
		}
		manifests[id] = s
		snaps = append(snaps, dated{id: id, time: s.Time, group: source{host: s.Host, root: s.Root}})
	}
	if len(snaps) == 0 {
		return newError("apply policy", "", ErrKeepsNothing, nil)
	}
	// A group the policy would empty is refused, so a source whose backups
	// stopped never loses its last snapshot to a time-based rule.
	ru.rep.Groups = pol.keepGroups(snaps, ru.start)
	kept := make(map[seal.ID]bool, len(snaps))
	for _, g := range ru.rep.Groups {
		if len(g.Kept) == 0 {
			return newError("apply policy", g.String(), ErrKeepsNothing, nil)
		}
		for _, id := range g.Kept {
			kept[id] = true
		}
	}
	for _, id := range snapIDs {
		if !kept[id] {
			ru.rep.Forgotten = append(ru.rep.Forgotten, id)
			continue
		}
		ru.rep.Kept = append(ru.rep.Kept, id)
		nodes := manifests[id].Nodes
		for i := range nodes {
			for _, c := range nodes[i].Chunks {
				ru.live[c] = true
			}
		}
	}

	for _, id := range ru.indexes {
		entries, err := r.ReadIndex(ru.ctx, id)
		if err != nil {
			return fromRepo("read index", err)
		}
		ru.entries = append(ru.entries, entries...)
	}
	// Every pack that holds a copy of a live chunk is live.
	indexed := make(map[seal.ID]bool)
	for _, e := range ru.entries {
		ru.byPack[e.Pack] = append(ru.byPack[e.Pack], e)
		if ru.live[e.Chunk] {
			ru.livePacks[e.Pack] = true
			indexed[e.Chunk] = true
		}
	}
	for c := range ru.live {
		if !indexed[c] {
			return newError("check index", "", ErrUnindexed, nil)
		}
	}
	for _, id := range packIDs {
		if !ru.livePacks[id] && ru.expired(id) {
			ru.removed[id] = true
			ru.rep.Removed = append(ru.rep.Removed, id)
		}
	}

	// Every pack is read before the first write, so what the reads show can
	// still stop the run.
	pl, err := ru.settle()
	if err != nil {
		return err
	}
	marked := ru.toMark(pl)
	ru.rep.Missing = ru.missingPacks()
	ru.rep.Dropped = pl.dropped
	ru.account(pl.entries, marked)
	if err := ru.reindex(pl.indexes); err != nil {
		return ru.stopped(err)
	}
	if ru.opts.DryRun {
		return nil
	}
	markID, err := ru.writeMark(marked)
	if err != nil {
		return err
	}
	if err := ru.remove(repo.KindSnapshot, ru.rep.Forgotten); err != nil {
		return err
	}
	if err := ru.remove(repo.KindIndex, ru.rep.Superseded); err != nil {
		return err
	}
	if err := ru.remove(repo.KindPack, ru.rep.Removed); err != nil {
		return err
	}
	old := slices.DeleteFunc(slices.Clone(ru.marks), func(id seal.ID) bool { return id == markID })
	return ru.remove(repo.KindMark, old)
}

// readMarks reads every mark. A mark that does not open
// stops the run: without it a pack could be removed too early.
func (ru *run) readMarks() error {
	r := ru.p.r
	ids, err := r.ListMarks(ru.ctx)
	if err != nil {
		return fromRepo("list marks", err)
	}
	ru.marks = ids
	for _, id := range ids {
		m, err := r.ReadMark(ru.ctx, id)
		if err != nil {
			return fromRepo("read mark", err)
		}
		for _, k := range m.Packs {
			if t, ok := ru.since[k.Pack]; !ok || k.Since.After(t) {
				ru.since[k.Pack] = k.Since
			}
		}
	}
	return nil
}

// settle returns the plan of the run. It builds the plan from what the store has said
// of the packs, and reads the packs that the plan needs. When a read or an answer
// changes what the run takes a pack for, settle builds the plan again, so the drops,
// the marks and the new indexes all follow the last answer about each pack. The store
// is asked for a pack once and a pack is read once, so this ends.
//
// The last step checks the entries that the indexes have after the run, not those
// that the plan leaves out: settle fails when a chunk of a kept snapshot has no copy
// among them. Before that it reads the packs of the chunk that it has not read, and a
// pack that such a read finds is a change like any other. A dry run fails without
// these reads.
func (ru *run) settle() (*plan, error) {
	for {
		// A failed check says nothing about the packs, so the run writes no mark for
		// it.
		lost, err := ru.checkStored(ru.entries)
		if err != nil {
			return nil, err
		}
		if len(lost) > 0 {
			if err := ru.noGoodCopy(lost); err != nil {
				return nil, err
			}
			continue
		}
		ru.changed = false
		pl, lost, err := ru.plan()
		if err != nil {
			return nil, ru.stopped(err)
		}
		if !ru.changed && len(lost) == 0 {
			if lost, err = ru.checkStored(pl.published()); err != nil {
				return nil, err
			}
		}
		switch {
		case ru.changed:
			continue
		case len(lost) > 0:
			if err := ru.noGoodCopy(lost); err != nil {
				return nil, err
			}
		default:
			return pl, nil
		}
	}
}

// learn keeps k as what the store has said of the pack id.
func (ru *run) learn(id seal.ID, k known) {
	old := ru.packs[id]
	ru.changed = ru.changed || k.denied != old.denied || k.missing() != old.missing()
	ru.packs[id] = k
}

// checkStored asks the store for every pack that entries name, because a listing can
// name a pack that is gone and leave out one that is there. checkStored returns one
// entry for each pack of the chunks in use of which the store holds no pack in
// entries. A copy that did not open when the run read its pack counts as not held.
// checkStored asks for a pack once and opens none, so a dry run makes the same check.
func (ru *run) checkStored(entries []repo.Entry) (lost []repo.Entry, err error) {
	held := make(map[seal.ID]bool)
	for _, e := range entries {
		k := ru.packs[e.Pack]
		if !k.asked {
			ok, err := ru.p.st.Exists(ru.ctx, ru.p.r.Layout().Name(repo.KindPack, e.Pack))
			if err != nil {
				return nil, fromRepo("check pack", err)
			}
			k.asked, k.denied = true, !ok
			ru.learn(e.Pack, k)
		}
		held[e.Chunk] = held[e.Chunk] || (!k.denied && !ru.unreadable(e))
	}
	seen := make(map[seal.ID]bool)
	for _, e := range entries {
		if ru.live[e.Chunk] && !held[e.Chunk] && !seen[e.Pack] {
			seen[e.Pack] = true
			lost = append(lost, e)
		}
	}
	return lost, nil
}

// unreadable reports whether the run read the pack of e, an index entry, and the
// chunk at e did not open. It is false for a pack that the run did not read.
func (ru *run) unreadable(e repo.Entry) bool {
	k, read := ru.checked[e.Pack]
	return read && !k.opened[e]
}

// noGoodCopy returns the error of a run that stops because the store holds no
// good copy of a chunk whose copies are at entries. It first reads the packs of
// entries and the missing ones. When the read of a missing pack fails, the run stops
// with the errors of these reads and writes no mark, also when another read changes
// what the run takes a pack for. Without such an error it returns nil after a change,
// because the plan can then use that pack. Otherwise the missing packs get their mark,
// so that the next backup stores their chunks again. When a read or the mark fails and
// nothing changed, the error it returns holds both. A dry run reads and marks nothing.
func (ru *run) noGoodCopy(entries []repo.Entry) error {
	err := newError("check copies", ru.packNames(entries), ErrNoGoodCopy, nil)
	if ru.opts.DryRun {
		return err
	}
	ru.changed = false
	ru.readMissing(entries)
	failed := errors.Join(ru.unread()...)
	switch {
	case ru.changed:
		return failed
	case failed != nil:
		return errors.Join(err, failed)
	}
	if markErr := ru.markDenied(); markErr != nil {
		return errors.Join(err, markErr)
	}
	return err
}

// missingPacks returns the packs that an index names and that are missing, in the
// order of their IDs.
func (ru *run) missingPacks() []seal.ID {
	var ids []seal.ID
	for id := range ru.byPack {
		if ru.packs[id].missing() {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b seal.ID) int { return bytes.Compare(a[:], b[:]) })
	return ids
}

// toMark returns the packs that the mark of the run names. These are the packs that
// no kept snapshot uses and the missing ones. A missing pack is marked also when a
// kept snapshot uses it, because a backup that needs it would fail. Its entries stay
// for the grace period: the pack can be one that a running backup has just written
// and the listing does not show yet.
//
// A pack in use that an earlier mark names keeps its mark, and one that the listing
// left out or the store denied before a read found it gets one, unless the pack is
// sound and lists every entry as the index does. Without a mark a damaged pack would stop the next backup that needs
// a chunk in it, and so would one that came back in another layout: the compressed
// and the uncompressed form of a pack have the same ID.
func (ru *run) toMark(pl *plan) map[seal.ID]bool {
	marked := make(map[seal.ID]bool)
	for id, k := range ru.packs {
		_, earlier := ru.since[id]
		named := pl.named[id]
		c, read := ru.checked[id]
		switch {
		case !ru.livePacks[id], k.missing():
			marked[id] = true
		case (k.back || earlier && len(named) > 0) && read && !c.usable(named):
			marked[id] = true
		}
	}
	for _, id := range ru.missingPacks() {
		marked[id] = true
	}
	return marked
}

// expired reports whether an earlier mark has named the pack id for the grace period.
func (ru *run) expired(id seal.ID) bool {
	t, ok := ru.since[id]
	return ok && !t.After(ru.start.Add(-ru.opts.Grace))
}

// account counts the packs that the run marks and keeps because no kept snapshot
// uses them, and adds the bytes the run removes and the bytes kept packs hold for
// no kept snapshot. entries are those that the run does not drop. A missing pack is
// not counted and holds no bytes.
func (ru *run) account(entries []repo.Entry, marked map[seal.ID]bool) {
	for id := range marked {
		if !ru.livePacks[id] && !ru.removed[id] && !ru.packs[id].missing() {
			ru.rep.Marked++
		}
	}
	type key struct{ pack, chunk seal.ID }
	seen := make(map[key]bool)
	partial := make(map[seal.ID]bool)
	for _, e := range entries {
		k := key{e.Pack, e.Chunk}
		if ru.packs[e.Pack].missing() || seen[k] {
			continue
		}
		seen[k] = true
		switch {
		case ru.removed[e.Pack]:
			ru.rep.RemovedBytes += int64(e.Length)
		case ru.livePacks[e.Pack] && !ru.live[e.Chunk]:
			partial[e.Pack] = true
			ru.rep.UnusedBytes += int64(e.Length)
		}
	}
	ru.rep.Partial = len(partial)
	// A removed pack that no index read names is sized from its own trailer, when it
	// opens. One that an index names is not read: its entries are counted above, or it
	// is missing.
	for _, id := range ru.rep.Removed {
		if len(ru.byPack[id]) > 0 {
			continue
		}
		if pk, err := ru.p.r.LoadPack(ru.ctx, id); err == nil {
			for _, e := range pk.Entries {
				ru.rep.RemovedBytes += int64(e.Length)
			}
		}
	}
}

// plan is what a run does with the index entries, as far as the run knows the packs.
type plan struct {
	// entries are the entries read without those that the run drops, and dropped
	// counts these.
	entries []repo.Entry
	dropped int
	// indexes holds the entries of each index to write. It is nil when the run
	// keeps the index it read.
	indexes [][]repo.Entry
	// named holds the entries that the indexes have after the run, by pack.
	named map[seal.ID][]repo.Entry
}

// published returns the entries that the indexes have after the run.
func (pl *plan) published() []repo.Entry {
	if pl.indexes == nil {
		return pl.entries
	}
	return slices.Concat(pl.indexes...)
}

// plan builds the plan from what the run knows of the packs, and reads the packs it
// needs to know more of. The run writes one index of the entries in packs that stay,
// when packs go, entries are dropped or more than one index was read, and none
// otherwise. An index has one entry for a chunk, so the other copies that choose
// returns go in further indexes. lost is what confirm returns. A dry run reads no
// pack.
func (ru *run) plan() (pl *plan, lost []repo.Entry, err error) {
	pl = &plan{named: make(map[seal.ID][]repo.Entry)}
	pl.entries = slices.DeleteFunc(slices.Clone(ru.entries), func(e repo.Entry) bool {
		return ru.packs[e.Pack].missing() && !ru.live[e.Chunk] && ru.expired(e.Pack)
	})
	pl.dropped = len(ru.entries) - len(pl.entries)
	if len(ru.removed) > 0 || pl.dropped > 0 || len(ru.indexes) > 1 {
		best, others, bad, err := ru.choose(pl.entries)
		if err != nil {
			return nil, nil, err
		}
		lost = bad
		for _, chosen := range append([]map[seal.ID]repo.Entry{best}, others...) {
			pl.indexes = append(pl.indexes, slices.Collect(maps.Values(chosen)))
		}
	}
	for _, e := range pl.published() {
		pl.named[e.Pack] = append(pl.named[e.Pack], e)
	}
	if ru.opts.DryRun {
		return pl, lost, nil
	}
	// toMark has to know whether these packs are sound. The store has said only that
	// it holds them.
	for id := range pl.named {
		if _, ok := ru.since[id]; !ok || !ru.livePacks[id] || ru.packs[id].missing() {
			continue
		}
		if _, err := ru.check(id); err != nil {
			return nil, nil, err
		}
	}
	return pl, lost, nil
}

// reindex writes the indexes that plan returned and names those they supersede. A
// dry run writes none.
func (ru *run) reindex(indexes [][]repo.Entry) error {
	if len(indexes) == 0 {
		return nil
	}
	written := make(map[seal.ID]bool)
	for i, entries := range indexes {
		if len(entries) == 0 || ru.opts.DryRun {
			continue
		}
		id, err := ru.p.r.WriteIndex(ru.ctx, entries)
		if err != nil {
			return fromRepo("write index", err)
		}
		written[id] = true
		if i == 0 {
			ru.rep.Index = id
		}
	}
	for _, id := range ru.indexes {
		if !written[id] {
			ru.rep.Superseded = append(ru.rep.Superseded, id)
		}
	}
	return nil
}

// choose returns one of entries for each chunk in the packs that stay. A pack that
// the store holds wins over one that it said it does not hold, a stored pack over one
// that the listing left out, then one that no earlier mark names over one that a
// mark names, as in LoadIndex, and then one in use over one this run marks. The
// packs of the other copies can go in a later run, so confirm checks the pack of
// the copy that stays, others holds the copies that have to stay beside it, and lost
// is what confirm returns. A dry run opens nothing.
func (ru *run) choose(entries []repo.Entry) (best map[seal.ID]repo.Entry, others []map[seal.ID]repo.Entry, lost []repo.Entry, err error) {
	rank := func(pack seal.ID) int {
		n := 0
		if ru.packs[pack].denied {
			n += 8
		}
		if !ru.packs[pack].stored() {
			n += 4
		}
		if _, ok := ru.since[pack]; ok {
			n += 2
		}
		if !ru.livePacks[pack] {
			n++
		}
		return n
	}
	best = make(map[seal.ID]repo.Entry)
	// copies holds every entry of the chunks that have more than one.
	copies := make(map[seal.ID][]repo.Entry)
	for _, e := range entries {
		if ru.removed[e.Pack] {
			continue
		}
		cur, dup := best[e.Chunk]
		if !dup {
			best[e.Chunk] = e
			continue
		}
		if e == cur || slices.Contains(copies[e.Chunk], e) {
			continue
		}
		if copies[e.Chunk] == nil {
			copies[e.Chunk] = []repo.Entry{cur}
		}
		copies[e.Chunk] = append(copies[e.Chunk], e)
	}
	for c, of := range copies {
		slices.SortStableFunc(of, func(a, b repo.Entry) int { return cmp.Compare(rank(a.Pack), rank(b.Pack)) })
		best[c] = of[0]
	}
	if ru.opts.DryRun {
		return best, nil, nil, nil
	}
	others, lost, err = ru.confirm(best, copies)
	return best, others, lost, err
}

// confirm sets best to the first copy of each chunk that opens in a sound pack
// and is in its trailer. A backup reuses a chunk only when its whole pack is good
// and lists it, so a copy next to a damaged chunk is no replacement for one in a
// sound pack. When no copy is in a sound pack, best is the first that opens. A
// pack is read only when the copies before it are not good, and once.
//
// When no copy of a live chunk opens, confirm returns its copies in lost, and the run
// stops: the new index would name one copy, and a later run would remove the packs of
// the others, although a failed read can hide a good one. The same holds for a chunk
// that no snapshot needs yet, when a stored pack was not found: a running backup can
// refer to that copy until the pack has been marked for the grace period.
//
// A pack that was not found can be one that a running backup has just written, and
// its copy can be the only good one, also of a chunk that a kept snapshot uses.
// When no copy of such a chunk is in a sound pack, confirm returns the copies that
// best does not name, each map with one for a chunk, so that none is lost before
// the pack can be read. The entries of a missing pack are here until it has been
// marked for the grace period and no kept snapshot uses the chunk.
func (ru *run) confirm(best map[seal.ID]repo.Entry, copies map[seal.ID][]repo.Entry) (others []map[seal.ID]repo.Entry, lost []repo.Entry, err error) {
	for c, of := range copies {
		found, whole, unsure, absent := false, false, ru.live[c], false
		for _, e := range of {
			k, err := ru.check(e.Pack)
			if err != nil {
				return nil, nil, err
			}
			pack := ru.packs[e.Pack]
			unsure = unsure || (pack.denied && pack.stored() && !ru.expired(e.Pack))
			absent = absent || pack.denied
			whole = !pack.denied && k.sound && k.listed[e]
			if pack.denied || !k.opened[e] || (found && !whole) {
				continue
			}
			best[c], found = e, true
			if whole {
				break
			}
		}
		if !found && unsure {
			lost = append(lost, of...)
			continue
		}
		if whole || !absent {
			continue
		}
		rest := slices.DeleteFunc(slices.Clone(of), func(e repo.Entry) bool { return e == best[c] })
		for i, e := range rest {
			if i == len(others) {
				others = append(others, make(map[seal.ID]repo.Entry))
			}
			others[i][c] = e
		}
	}
	return others, lost, nil
}

// packNames returns the object names of the packs that entries are in.
func (ru *run) packNames(entries []repo.Entry) string {
	var names []string
	for _, e := range entries {
		if n := ru.p.r.Layout().Name(repo.KindPack, e.Pack); !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return strings.Join(names, ", ")
}

// checked is what check found in a pack.
type checked struct {
	// sound is set when the pack is stored and every chunk in it opens.
	sound bool
	// listed holds the entries of the trailer, true for those that open.
	listed map[repo.Entry]bool
	// opened holds the entries that the indexes have for the pack, true for those
	// that open. It is empty when the pack is missing or its trailer is damaged.
	opened map[repo.Entry]bool
}

// usable reports whether the pack is sound and lists every one of entries as the
// index does. Only such a pack can go without a mark that names it.
func (k checked) usable(entries []repo.Entry) bool {
	return k.sound && !slices.ContainsFunc(entries, func(e repo.Entry) bool { return !k.listed[e] })
}

// check reads the pack id and opens every chunk in it, and the chunks at the index
// entries of the pack, which can differ from its trailer. It keeps what it found,
// so a pack is read once in a run. It keeps the error of a read that fails until a
// later read of the same pack does not.
func (ru *run) check(id seal.ID) (k checked, err error) {
	if k, ok := ru.checked[id]; ok {
		return k, nil
	}
	defer func() {
		if err != nil {
			ru.failed[id] = err
			return
		}
		delete(ru.failed, id)
	}()
	p, absent, err := ru.load(id)
	if err != nil {
		return checked{}, err
	}
	k = checked{opened: make(map[repo.Entry]bool)}
	if p != nil {
		k.sound = true
		k.listed = make(map[repo.Entry]bool, len(p.Entries))
		for _, e := range p.Entries {
			if k.listed[e], err = ru.opens(p, e); err != nil {
				return checked{}, err
			}
			k.sound = k.sound && k.listed[e]
		}
		for _, e := range ru.byPack[id] {
			if _, done := k.opened[e]; done {
				continue
			}
			ok, listed := k.listed[e]
			if !listed {
				if ok, err = ru.opens(p, e); err != nil {
					return checked{}, err
				}
			}
			k.opened[e] = ok
		}
	}
	ru.checked[id] = k
	// The read is later than every other answer about the pack.
	said := ru.packs[id]
	said.back = said.back || (!absent && (said.denied || !said.listed))
	said.denied = absent
	ru.learn(id, said)
	return k, nil
}

// load reads a pack. It returns nil when the pack is missing or damaged, and
// absent is set when the store answered that it does not hold the pack.
func (ru *run) load(id seal.ID) (p *repo.Pack, absent bool, err error) {
	p, err = ru.p.r.LoadPack(ru.ctx, id)
	switch {
	case err == nil:
		return p, false, nil
	case errors.Is(err, repo.ErrCorrupt):
		return nil, errors.Is(err, store.ErrNotFound), nil
	default:
		return nil, false, fromRepo("check pack", err)
	}
}

// opens reports whether the chunk at e opens in p, the pack load returned.
func (ru *run) opens(p *repo.Pack, e repo.Entry) (bool, error) {
	const op = "check pack"
	if err := ru.ctx.Err(); err != nil {
		return false, newError(op, "", ErrCanceled, err)
	}
	_, err := p.Chunk(e)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, repo.ErrCorrupt):
		return false, nil
	default:
		return false, fromRepo(op, err)
	}
}

// writeMark records the packs marked, each with the time it was first marked.
func (ru *run) writeMark(marked map[seal.ID]bool) (seal.ID, error) {
	// The time is taken now, not at the start, so no backup that has not
	// read this mark starts later than the time recorded.
	now := ru.now().UTC()
	m := &repo.Mark{Time: now, Packs: make([]repo.Marked, 0, len(marked))}
	for id := range marked {
		t, ok := ru.since[id]
		if !ok {
			t = now
		}
		m.Packs = append(m.Packs, repo.Marked{Pack: id, Since: t})
	}
	slices.SortFunc(m.Packs, func(a, b repo.Marked) int { return bytes.Compare(a.Pack[:], b.Pack[:]) })
	id, err := ru.p.r.WriteMark(ru.ctx, m)
	if err != nil {
		return seal.ID{}, fromRepo("write mark", err)
	}
	return id, nil
}

// stopped returns err, the error of a run that ends before it writes its mark, but
// not because the store failed to say whether it holds a pack. The missing packs get
// their mark first, those that the run takes as missing and every other pack that a
// read of the run did not find, also when no kept snapshot uses it. noGoodCopy has
// done this when err is ErrNoGoodCopy. When the read of a missing pack fails, the run
// writes no mark. The error it returns holds the errors of these reads or that of the
// mark too. A dry run reads and marks nothing.
func (ru *run) stopped(err error) error {
	if ru.opts.DryRun || errors.Is(err, ErrNoGoodCopy) {
		return err
	}
	ru.readMissing(nil)
	if failed := ru.unread(); len(failed) > 0 {
		// err can be the error of such a read.
		failed = slices.DeleteFunc(failed, func(e error) bool { return errors.Is(err, e) })
		return errors.Join(append([]error{err}, failed...)...)
	}
	if markErr := ru.markDenied(); markErr != nil {
		return errors.Join(err, markErr)
	}
	return err
}

// readMissing reads the packs of entries, and the missing packs that no earlier mark
// names. It goes on after a read that fails, unless the run was canceled. unread
// returns the errors.
func (ru *run) readMissing(entries []repo.Entry) {
	var ids []seal.ID
	for _, e := range entries {
		ids = append(ids, e.Pack)
	}
	for _, id := range ru.missingPacks() {
		if _, ok := ru.since[id]; !ok && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if _, err := ru.check(id); err != nil && ru.ctx.Err() != nil {
			return
		}
	}
}

// unread returns the error of each missing pack whose last read failed, in the order
// of the pack IDs. The run does not know whether the store holds such a pack.
func (ru *run) unread() []error {
	var errs []error
	for _, id := range ru.missingPacks() {
		if err := ru.failed[id]; err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// markDenied marks the packs that a read of the run did not find. Without a mark the
// next backup would try to reuse such a pack and fail, although the source still has
// its chunks, and the grace period of a pack that nothing uses would never start. The
// mark takes nothing away: the indexes stay, so a pack that a running backup has
// just written stays in use. A pack that an earlier mark names keeps that one.
func (ru *run) markDenied() error {
	missing := make(map[seal.ID]bool)
	for id := range ru.checked {
		if _, ok := ru.since[id]; ru.packs[id].denied && !ok {
			missing[id] = true
		}
	}
	if len(missing) == 0 {
		return nil
	}
	_, err := ru.writeMark(missing)
	return err
}

// remove deletes each object of kind k. An object that the store answers with
// ErrNotFound is already gone and counts as removed. Every other error stops the
// run, without a read of the object: a server can answer a read with not found
// because its backend failed, and a run that went on would remove the packs of a
// snapshot that is still stored. A rerun lists the store again, so it does not
// delete an object that is gone.
func (ru *run) remove(k repo.Kind, ids []seal.ID) error {
	op := "remove " + kindName(k)
	for _, id := range ids {
		name := ru.p.r.Layout().Name(k, id)
		err := ru.p.st.Remove(ru.ctx, name)
		if err == nil || errors.Is(err, store.ErrNotFound) {
			continue
		}
		e := fromRepo(op, err)
		e.Object = name
		return e
	}
	return nil
}

func kindName(k repo.Kind) string {
	switch k {
	case repo.KindSnapshot:
		return "snapshot"
	case repo.KindIndex:
		return "index"
	case repo.KindPack:
		return "pack"
	default:
		return "mark"
	}
}
