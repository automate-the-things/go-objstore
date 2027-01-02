package prune

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// failGet has the store answer a read of each pack in fails with its error. The
// store still lists the pack and says that it holds it.
func (fx *fixture) failGet(fails map[seal.ID]error) {
	named := make(map[string]error, len(fails))
	for id, err := range fails {
		named[fx.r.Layout().Name(repo.KindPack, id)] = err
	}
	fx.st.fail = func(op, name string) error {
		if op == "get" {
			return named[name]
		}
		return nil
	}
}

// onlyMarksAdded checks that the store holds what it held before, and nothing new
// but marks.
func (fx *fixture) onlyMarksAdded(t *testing.T, before map[string]string) {
	t.Helper()
	after := contents(fx.mem)
	for name, data := range before {
		if after[name] != data {
			t.Fatalf("the stopped run removed or changed %s", name)
		}
		delete(after, name)
	}
	for name := range after {
		if !strings.Contains(name, "/marks/") {
			t.Fatalf("the stopped run wrote %s", name)
		}
	}
}

// TestEveryCopyGoneWhenRead prunes when both packs of a chunk that the kept
// snapshot uses are gone as the run reads them, and no mark names either. The run
// stops, marks both, and the next backup stores the chunk again.
func TestEveryCopyGoneWhenRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	fx := newFixture(t)
	_, _, packs1, packs2 := fx.twoCopies(t, small)
	id := fx.backupOf(t, "h1", "h1", t0, a)
	gone := map[seal.ID]bool{packs1[0]: true, packs2[0]: true}
	fx.failGet(map[seal.ID]error{packs1[0]: store.ErrNotFound, packs2[0]: store.ErrNotFound})

	_, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
	assertPruneError(t, err, ErrNoGoodCopy)
	if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, gone) {
		t.Fatalf("marked packs %v, %v; want %v", got, err, gone)
	}

	fx.st.fail = nil
	fx.lose(t, gone)
	again := fx.backupOf(t, "h1", "h1", mark.Add(time.Hour), a)
	fx.restored(t, id, a)
	fx.pruneAll(t, func() { fx.restored(t, again, a) })
	fx.verify(t, false)
}

// TestOnlyCopyDamagedWhenRead prunes when the only copy of a chunk that the kept
// snapshot uses does not open, in a pack that the run reads for another reason. The
// run stops and removes nothing, because the older snapshot is the last one that
// restores. With the pack good again, the same run forgets the older one.
func TestOnlyCopyDamagedWhenRead(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	files := map[string][]byte{"a": small, "b": content(6, 1<<10)}
	older := map[string][]byte{"c": fileC}
	// flip changes a byte of pack id: the one at offset, from the end when negative.
	flip := func(t *testing.T, fx *fixture, id seal.ID, offset int) {
		t.Helper()
		name := fx.r.Layout().Name(repo.KindPack, id)
		data, err := fx.mem.Get(context.Background(), name)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		data = bytes.Clone(data)
		if offset < 0 {
			offset += len(data)
		}
		data[offset] ^= 1
		fx.mem.Replace(name, data)
	}
	// marked backs up files and marks the pack they are in.
	marked := func(t *testing.T, fx *fixture) seal.ID {
		t.Helper()
		_, packs := fx.stopped(t, "h1", files)
		fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), files)
		fx.markPacks(t, t0, packs)
		return packs[0]
	}
	for name, prepare := range map[string]func(*testing.T, *fixture) (seal.ID, func()){
		"chunk in a marked pack": func(t *testing.T, fx *fixture) (seal.ID, func()) {
			id := marked(t, fx)
			return id, func() { flip(t, fx, id, 0) }
		},
		"trailer of a marked pack": func(t *testing.T, fx *fixture) (seal.ID, func()) {
			id := marked(t, fx)
			return id, func() { flip(t, fx, id, -5) }
		},
		// The run reads the pack for the chunks of a, which are in another one too.
		"chunk beside a second copy": func(t *testing.T, fx *fixture) (seal.ID, func()) {
			_, _, other, both := fx.twoCopies(t, small)
			fx.markPacks(t, t0, other)
			fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), files)
			return both[0], func() { fx.damageLast(t, both[0], nil) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			old := fx.backupOf(t, "h1", "h1", t0, older)
			bad, damage := prepare(t, fx)
			badName := fx.r.Layout().Name(repo.KindPack, bad)
			good, err := fx.mem.Get(context.Background(), badName)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			good = bytes.Clone(good)
			damage()
			before := contents(fx.mem)

			_, err = fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
			if e := assertPruneError(t, err, ErrNoGoodCopy); !strings.Contains(e.Object, badName) {
				t.Fatalf("error %v does not name the pack %s", e, badName)
			}
			fx.onlyMarksAdded(t, before)
			fx.restored(t, old, older)

			fx.mem.Replace(badName, good)
			rep := fx.run(t, Policy{Last: 1}, mark)
			if len(rep.Forgotten) != 1 || rep.Forgotten[0] != old {
				t.Fatalf("forgotten %v, want %s", rep.Forgotten, old)
			}
			fx.restored(t, rep.Kept[0], files)
		})
	}
}

// TestSharedPackGoneWhenRead has a marked pack go as the run reads it. The pack
// holds a second copy of the chunks that the kept snapshot uses, and a chunk that
// nothing uses, so the new index still names it. The run never counted the pack as
// one that no kept snapshot uses, and it does not take it off that count.
func TestSharedPackGoneWhenRead(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	fx := newFixture(t)
	_, _, _, gone := fx.twoCopies(t, small)
	fx.markPacks(t, t0, gone)
	id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
	fx.failGet(map[seal.ID]error{gone[0]: store.ErrNotFound})

	rep := fx.run(t, Policy{Last: 1}, mark)
	if rep.Marked != 0 || !slices.Equal(rep.Missing, gone) {
		t.Fatalf("%d marked, missing %v; want none marked and %v missing", rep.Marked, rep.Missing, gone)
	}
	fx.restored(t, id, a)
}

// TestPackBackWhenRead has the store hold no pack b when prune asks for it, and hold
// it again when prune reads it. The other copy of the chunk that the kept snapshot
// uses does not open. The run takes b as the good copy: it neither fails nor reports
// b as missing, and it marks b only when a chunk in b does not open.
func TestPackBackWhenRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unlisted, damaged bool
	}{
		"listed":                         {},
		"not listed":                     {unlisted: true},
		"listed, beside a damaged chunk": {damaged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			small := content(5, 2<<10)
			a := map[string][]byte{"a": small}
			fx := newFixture(t)
			_, _, bad, back := fx.twoCopies(t, small)
			id := fx.backupOf(t, "h1", "h1", t0, a)
			if tc.damaged {
				fx.damageLast(t, back[0], fx.chunksOf(t, id))
			}
			fx.damage(t, bad)
			backName := fx.r.Layout().Name(repo.KindPack, back[0])
			if tc.unlisted {
				fx.st.hide = map[string]bool{backName: true}
			}
			held := fx.lose(t, map[seal.ID]bool{back[0]: true})
			if !tc.unlisted {
				fx.st.stale = []string{backName}
			}
			fx.st.fail = func(op, name string) error {
				if data, ok := held[name]; ok && op == "get" {
					fx.mem.Replace(name, data)
				}
				return nil
			}

			rep := fx.run(t, Policy{Last: 1}, mark)
			if len(rep.Missing) != 0 {
				t.Fatalf("missing %v, want none", rep.Missing)
			}
			if got, err := fx.r.Condemned(context.Background()); err != nil || got[back[0]] != tc.damaged {
				t.Fatalf("marked packs %v, %v; want %s marked: %t", got, err, back[0], tc.damaged)
			}
			fx.st.fail, fx.st.hide, fx.st.stale = nil, nil, nil
			fx.restored(t, id, a)
			fx.pruneAll(t, func() { fx.restored(t, id, a) })
		})
	}
}

// TestExpiredPackGoneWhenRead has a pack go as the run reads it, after it was marked
// for the grace period. The pack holds a chunk that the kept snapshot uses, with a
// good copy in another pack, and the file b, which nothing uses. The run drops and
// counts the entries of b, and no index names the pack. It reads no pack twice.
func TestExpiredPackGoneWhenRead(t *testing.T) {
	t.Parallel()
	small, b := content(5, 2<<10), content(6, 1<<10)
	for name, second := range map[string]bool{"only copy of b": false, "other copy of b beside a damaged chunk": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			a := map[string][]byte{"a": small}
			fx := newFixture(t)
			// Each backup stores its files while the one before it has written nothing.
			var gone, other []seal.ID
			fx.hook.on = "/packs/"
			fx.hook.before = func() {
				if second {
					fx.hook.before = func() {
						_, other = fx.stopped(t, "h3", map[string][]byte{"b": b, "c": content(7, 1<<10)})
					}
				}
				_, gone = fx.stopped(t, "h2", map[string][]byte{"a": small, "b": b})
			}
			fx.stopped(t, "h1", a)
			id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
			if second {
				fx.damageLast(t, other[0], nil)
			}
			fx.markPacks(t, t0, gone)
			live := fx.chunksOf(t, id)
			unused := 0
			for _, e := range fx.indexed(t, gone[0]) {
				if !live[e.Chunk] {
					unused++
				}
			}
			if len(gone) != 1 || unused == 0 {
				t.Fatalf("packs %v with %d unused chunks, want one with some", gone, unused)
			}
			fx.failGet(map[seal.ID]error{gone[0]: store.ErrNotFound})
			get, reads := fx.st.fail, map[string]int{}
			fx.st.fail = func(op, name string) error {
				if op == "get" && strings.Contains(name, "/packs/") {
					reads[name]++
				}
				return get(op, name)
			}

			rep := fx.run(t, Policy{Last: 1}, sweep)
			if rep.Dropped != unused || !slices.Equal(rep.Missing, gone) || len(rep.Removed) != 0 {
				t.Fatalf("%d dropped, missing %v, removed %v; want %d dropped, %v missing and none removed",
					rep.Dropped, rep.Missing, rep.Removed, unused, gone)
			}
			if left := fx.indexed(t, gone[0]); len(left) != 0 {
				t.Fatalf("%d index entries name the missing pack, want none", len(left))
			}
			if got, err := fx.r.Condemned(ctx); err != nil || !got[gone[0]] {
				t.Fatalf("marked packs %v, %v; want %s", got, err, gone[0])
			}
			for name, n := range reads {
				if n != 1 {
					t.Fatalf("read %s %d times", name, n)
				}
			}
			fx.restored(t, id, a)
		})
	}
}

// indexed returns the entries that the indexes have for pack id.
func (fx *fixture) indexed(t *testing.T, id seal.ID) []repo.Entry {
	t.Helper()
	ctx := context.Background()
	indexes, err := fx.r.ListIndexes(ctx)
	if err != nil {
		t.Fatalf("ListIndexes: %v", err)
	}
	var found []repo.Entry
	for _, ix := range indexes {
		entries, err := fx.r.ReadIndex(ctx, ix)
		if err != nil {
			t.Fatalf("ReadIndex: %v", err)
		}
		for _, e := range entries {
			if e.Pack == id {
				found = append(found, e)
			}
		}
	}
	return found
}

// TestGoneWhenReadThenStops has a run find one copy gone and then stop at a store
// error: at the read of the other copy, or at the write of the index. The run
// returns that error and marks the pack that is gone.
func TestGoneWhenReadThenStops(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(fx *fixture, gone, other seal.ID){
		"read of the other copy": func(fx *fixture, gone, other seal.ID) {
			fx.failGet(map[seal.ID]error{gone: store.ErrNotFound, other: errDown})
		},
		"write of the index": func(fx *fixture, gone, _ seal.ID) {
			fx.failGet(map[seal.ID]error{gone: store.ErrNotFound})
			get, put := fx.st.fail, failOn("put", "/index")
			fx.st.fail = func(op, name string) error {
				if err := get(op, name); err != nil {
					return err
				}
				return put(op, name)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			small := content(5, 2<<10)
			fx := newFixture(t)
			_, _, other, gone := fx.twoCopies(t, small)
			// Prune tries a copy that a mark names last.
			fx.markPacks(t, t0, other)
			fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), map[string][]byte{"a": small})
			fails(fx, gone[0], other[0])

			_, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
			assertPruneError(t, err, ErrRepository, errDown)
			if got, err := fx.r.Condemned(ctx); err != nil || !got[gone[0]] {
				t.Fatalf("marked packs %v, %v; want %s", got, err, gone[0])
			}
		})
	}
}

// TestStopsWithoutMark has the write of the mark fail after a store error stopped the
// run. The run returns both errors, the one that stopped it first.
func TestStopsWithoutMark(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	fx := newFixture(t)
	_, _, other, gone := fx.twoCopies(t, small)
	fx.markPacks(t, t0, other)
	fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), map[string][]byte{"a": small})
	fx.failGet(map[seal.ID]error{gone[0]: store.ErrNotFound, other[0]: errDown})
	get, put := fx.st.fail, failOn("put", "/marks/")
	fx.st.fail = func(op, name string) error {
		if err := get(op, name); err != nil {
			return err
		}
		return put(op, name)
	}

	_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
	if e := assertPruneError(t, err, ErrRepository, errDown); e.Op != "check pack" || !strings.Contains(err.Error(), "write mark") {
		t.Fatalf("error %v; want the failed check of the pack and then the failed mark", err)
	}
}

// TestMissingPackNotReadable loses both packs of a chunk that the kept snapshot
// uses, and the read of the first one fails. The run returns that error and changes
// nothing. Once the store answers the read, the next run marks both packs.
func TestMissingPackNotReadable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	fx := newFixture(t)
	_, _, packs1, packs2 := fx.twoCopies(t, small)
	fx.backupOf(t, "h1", "h1", t0, map[string][]byte{"a": small})
	// The run reads the missing packs in the order of their IDs.
	first, last := packs1[0], packs2[0]
	if bytes.Compare(first[:], last[:]) > 0 {
		first, last = last, first
	}
	fx.lose(t, map[seal.ID]bool{first: true, last: true})
	fx.failGet(map[seal.ID]error{first: errDown})
	before := contents(fx.mem)

	opts := Options{Now: func() time.Time { return mark }}
	_, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
	assertPruneError(t, err, ErrNoGoodCopy, ErrRepository, errDown)
	sameContents(t, before, contents(fx.mem))

	fx.st.fail = nil
	_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
	assertPruneError(t, err, ErrNoGoodCopy)
	if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, map[seal.ID]bool{first: true, last: true}) {
		t.Fatalf("marked packs %v, %v; want %s and %s", got, err, first, last)
	}
}

// TestUnrelatedPackNotReadable has the store answer that it holds no pack of the kept
// snapshot, and a read then finds them, while the read of a missing pack that no
// snapshot uses fails. Each run returns that error and changes nothing, and the next
// one reads the pack again. Once the read says that the pack is gone, the run marks it
// and forgets the older snapshot.
func TestUnrelatedPackNotReadable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newFixture(t)
	_, unread, _ := fx.lost(t)
	files := map[string][]byte{"c": fileC}
	kept := fx.backup(t, t0.Add(2*time.Hour), files)
	held := fx.lose(t, fx.packsOf(t, fx.chunksOf(t, kept)))
	before := contents(fx.mem)
	fails := make(map[string]error, len(unread))
	for id := range unread {
		fails[fx.r.Layout().Name(repo.KindPack, id)] = errDown
	}
	reads := map[string]int{}
	fx.st.fail = func(op, name string) error {
		if op != "get" {
			return nil
		}
		reads[name]++
		if data, ok := held[name]; ok {
			fx.mem.Replace(name, data)
		}
		return fails[name]
	}

	for i := range 2 {
		for name := range held {
			fx.mem.Delete(name)
		}
		rep, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
		if err == nil {
			t.Fatalf("run %d: no error, forgot %v and took %v as missing", i, rep.Forgotten, rep.Missing)
		}
		assertPruneError(t, err, ErrRepository, errDown)
		if errors.Is(err, ErrNoGoodCopy) {
			t.Fatalf("run %d: error %v; the read found the packs of the kept snapshot", i, err)
		}
		for name := range held {
			fx.mem.Delete(name)
		}
		sameContents(t, before, contents(fx.mem))
		for name := range fails {
			if reads[name] != i+1 {
				t.Fatalf("run %d: %d reads of %s, want one in each run", i, reads[name], name)
			}
		}
	}

	clear(fails)
	rep := fx.run(t, Policy{Last: 1}, mark)
	if len(rep.Forgotten) != 1 || len(rep.Missing) != len(unread) {
		t.Fatalf("forgot %v, missing %v; want one snapshot and %d packs", rep.Forgotten, rep.Missing, len(unread))
	}
	got, err := fx.r.Condemned(ctx)
	if err != nil {
		t.Fatalf("Condemned: %v", err)
	}
	for id := range unread {
		if !got[id] {
			t.Fatalf("marked packs %v; want %s among them", got, id)
		}
	}
	fx.restored(t, kept, files)
}

// TestStopsWithMissingPackNotReadable has the write of the index fail after a read
// found one pack gone, and then the read of another missing pack. The run returns both
// errors and changes nothing.
func TestStopsWithMissingPackNotReadable(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	errPut := errors.New("write refused")
	fx := newFixture(t)
	_, _, other, gone := fx.twoCopies(t, small)
	_, unread := fx.stopped(t, "h3", map[string][]byte{"c": content(7, 1<<10)})
	fx.markPacks(t, t0, other)
	fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), map[string][]byte{"a": small})
	fx.lose(t, map[seal.ID]bool{unread[0]: true})
	fx.failGet(map[seal.ID]error{gone[0]: store.ErrNotFound, unread[0]: errDown})
	get := fx.st.fail
	fx.st.fail = func(op, name string) error {
		if op == "put" && strings.Contains(name, "/index/") {
			return errPut
		}
		return get(op, name)
	}
	before := contents(fx.mem)

	_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
	if e := assertPruneError(t, err, ErrRepository, errPut, errDown); e.Op != "write index" {
		t.Fatalf("op %q, want the error that stopped the run first", e.Op)
	}
	sameContents(t, before, contents(fx.mem))
}

// TestUnusedChunkWithoutGoodCopy has a pack go as the run reads it, while the store
// still lists it and says that it holds it. The pack has a chunk that no kept snapshot
// uses, and the other copy of that chunk is damaged. A run stops and marks the pack,
// and its entries stay for the grace period. After that the run forgets the older
// snapshot, and no index names the pack.
func TestUnusedChunkWithoutGoodCopy(t *testing.T) {
	t.Parallel()
	small, b := content(5, 2<<10), content(6, 1<<10)
	for name, tc := range map[string]struct {
		kept map[string][]byte
		// packs stores the two packs that share the unused chunk. It is the first
		// chunk of the damaged one.
		packs func(t *testing.T, fx *fixture) (gone, damaged seal.ID)
	}{
		"pack that nothing uses": {
			kept: map[string][]byte{"d": fileB},
			packs: func(t *testing.T, fx *fixture) (gone, damaged seal.ID) {
				_, _, packs1, packs2 := fx.twoCopies(t, small)
				return packs1[0], packs2[0]
			},
		},
		"pack with a chunk of the kept snapshot": {
			kept: map[string][]byte{"a": small},
			packs: func(t *testing.T, fx *fixture) (gone, damaged seal.ID) {
				var second, third []seal.ID
				fx.hook.on = "/packs/"
				fx.hook.before = func() {
					fx.hook.before = func() {
						_, third = fx.stopped(t, "h3", map[string][]byte{"b": b, "c": content(7, 1<<10)})
					}
					_, second = fx.stopped(t, "h2", map[string][]byte{"a": small, "b": b})
				}
				fx.stopped(t, "h1", map[string][]byte{"a": small})
				return second[0], third[0]
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fx := newFixture(t)
			old := fx.backupOf(t, "h1", "h1", t0, map[string][]byte{"c": fileC})
			gone, damaged := tc.packs(t, fx)
			id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), tc.kept)
			fx.damage(t, []seal.ID{damaged})
			fx.failGet(map[seal.ID]error{gone: store.ErrNotFound})
			before, named := contents(fx.mem), len(fx.indexed(t, gone))

			// The second run stops too, and it does not start the period again.
			for _, at := range []time.Time{mark, mark.Add(DefaultGrace / 2)} {
				_, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return at }})
				assertPruneError(t, err, ErrNoGoodCopy)
				fx.onlyMarksAdded(t, before)
				if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, map[seal.ID]bool{gone: true}) {
					t.Fatalf("marked packs %v, %v; want only %s", got, err, gone)
				}
				if left := len(fx.indexed(t, gone)); left != named {
					t.Fatalf("%d index entries name the missing pack, want %d", left, named)
				}
			}

			rep := fx.run(t, Policy{Last: 1}, sweep)
			if !slices.Equal(rep.Forgotten, []seal.ID{old}) {
				t.Fatalf("forgotten %v, want %s", rep.Forgotten, old)
			}
			if left := fx.indexed(t, gone); len(left) != 0 {
				t.Fatalf("%d index entries name the missing pack, want none", len(left))
			}
			fx.restored(t, id, tc.kept)
			fx.run(t, Policy{Last: 1}, sweep.Add(2*DefaultGrace))
			fx.verify(t, false)
			fx.restored(t, id, tc.kept)
		})
	}
}

// TestKeptChunkWithoutGoodCopy has one pack of a chunk that the kept snapshot uses go,
// and the other one is damaged. Every run stops, also after the missing pack has been
// marked for the grace period: it forgets no snapshot, and the index entries of the
// pack stay. When the pack is back, the kept snapshot restores and prune goes on.
func TestKeptChunkWithoutGoodCopy(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a, older := map[string][]byte{"a": small}, map[string][]byte{"c": fileC}
	for name, lose := range map[string]func(t *testing.T, fx *fixture, gone seal.ID){
		"gone when read": func(_ *testing.T, fx *fixture, gone seal.ID) {
			fx.failGet(map[seal.ID]error{gone: store.ErrNotFound})
		},
		"not listed": func(t *testing.T, fx *fixture, gone seal.ID) {
			t.Helper()
			fx.lose(t, map[seal.ID]bool{gone: true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fx := newFixture(t)
			old := fx.backupOf(t, "h1", "h1", t0, older)
			_, _, packs1, packs2 := fx.twoCopies(t, small)
			gone, goneName := packs1[0], fx.r.Layout().Name(repo.KindPack, packs1[0])
			id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
			fx.damage(t, packs2)
			good, err := fx.mem.Get(ctx, goneName)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			good = bytes.Clone(good)
			lose(t, fx, gone)
			before, named := contents(fx.mem), len(fx.indexed(t, gone))
			if named == 0 {
				t.Fatalf("no index entry names the pack %s", gone)
			}

			for _, at := range []time.Time{mark, sweep, sweep.Add(DefaultGrace)} {
				_, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return at }})
				if e := assertPruneError(t, err, ErrNoGoodCopy); !strings.Contains(e.Object, goneName) {
					t.Fatalf("error %v does not name the pack %s", e, goneName)
				}
				fx.onlyMarksAdded(t, before)
				if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, map[seal.ID]bool{gone: true}) {
					t.Fatalf("marked packs %v, %v; want only %s", got, err, gone)
				}
				if left := len(fx.indexed(t, gone)); left != named {
					t.Fatalf("%d index entries name the missing pack, want %d", left, named)
				}
			}
			fx.restored(t, old, older)

			fx.st.fail = nil
			fx.mem.Replace(goneName, good)
			rep := fx.run(t, Policy{Last: 1}, sweep.Add(DefaultGrace))
			if !slices.Equal(rep.Forgotten, []seal.ID{old}) {
				t.Fatalf("forgotten %v, want %s", rep.Forgotten, old)
			}
			fx.restored(t, id, a)
			// One run marks the damaged pack, and the next one removes it.
			for _, at := range []time.Time{sweep.Add(2 * DefaultGrace), sweep.Add(3 * DefaultGrace)} {
				fx.run(t, Policy{Last: 1}, at)
				fx.restored(t, id, a)
			}
			fx.verify(t, false)
		})
	}
}

// TestMarkedPackNotListed prunes when the listing leaves out the packs of the kept
// snapshot, which an earlier mark names, and the store answers that it holds them. The
// run reads them: it changes nothing when they are damaged, and takes them as stored
// when they are sound. A dry run reads none of them.
func TestMarkedPackNotListed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dry, damaged bool
	}{
		"damaged":          {damaged: true},
		"sound":            {},
		"damaged, dry run": {dry: true, damaged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			older, a := map[string][]byte{"b": fileB}, map[string][]byte{"a": fileA}
			fx := newFixture(t)
			old := fx.backup(t, t0, older)
			kept := fx.backup(t, t0.Add(time.Hour), a)
			packs := slices.Collect(maps.Keys(fx.packsOf(t, fx.chunksOf(t, kept))))
			fx.markPacks(t, t0, packs)
			if tc.damaged {
				fx.damage(t, packs)
			}
			fx.st.hide = map[string]bool{}
			for _, id := range packs {
				fx.st.hide[fx.r.Layout().Name(repo.KindPack, id)] = true
			}
			reads := 0
			fx.st.fail = func(op, object string) error {
				if op == "get" && fx.st.hide[object] {
					reads++
				}
				return nil
			}
			before := contents(fx.mem)

			rep, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{DryRun: tc.dry, Now: func() time.Time { return mark }})
			switch {
			case tc.dry:
				if err != nil || reads != 0 || len(rep.Missing) != 0 {
					t.Fatalf("report %+v, %v after %d reads; want no missing pack and no read", rep, err, reads)
				}
				sameContents(t, before, contents(fx.mem))
			case tc.damaged:
				e := assertPruneError(t, err, ErrNoGoodCopy)
				for object := range fx.st.hide {
					if !strings.Contains(e.Object, object) {
						t.Fatalf("error %v does not name the pack %s", e, object)
					}
				}
				sameContents(t, before, contents(fx.mem))
				fx.restored(t, old, older)
			default:
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if len(rep.Missing) != 0 || !slices.Equal(rep.Forgotten, []seal.ID{old}) {
					t.Fatalf("missing %v, forgotten %v; want none missing and %s forgotten", rep.Missing, rep.Forgotten, old)
				}
				if got, err := fx.r.Condemned(ctx); err != nil || slices.ContainsFunc(packs, func(id seal.ID) bool { return got[id] }) {
					t.Fatalf("marked packs %v, %v; want none of the packs that were read", got, err)
				}
				fx.restored(t, kept, a)
			}
		})
	}
}

// TestGoodCopyMarkedDuringBackup prunes while a backup refers to the only good copy
// of a chunk and has not stored its snapshot, and the read does not find the pack of
// that copy. The run marks the pack, and it stays in use: the snapshot restores then
// and after every later run.
func TestGoodCopyMarkedDuringBackup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	fx := newFixture(t)
	fx.backup(t, t0, map[string][]byte{"c": fileC})
	_, _, packs1, packs2 := fx.twoCopies(t, small)
	fx.hook.on = "/snapshots/"
	fx.hook.before = func() {
		// The backup refers to the copy that the index prefers.
		p, err := fx.r.LoadPack(ctx, packs1[0])
		if err != nil {
			t.Fatalf("LoadPack: %v", err)
		}
		good, bad := packs1, packs2
		if !fx.packsOf(t, map[seal.ID]bool{p.Entries[0].Chunk: true})[good[0]] {
			good, bad = bad, good
		}
		fx.damage(t, bad)
		fx.failGet(map[seal.ID]error{good[0]: store.ErrNotFound})
		before := contents(fx.mem)
		_, err = fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
		assertPruneError(t, err, ErrNoGoodCopy)
		fx.onlyMarksAdded(t, before)
		if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, map[seal.ID]bool{good[0]: true}) {
			t.Fatalf("marked packs %v, %v; want only %s", got, err, good[0])
		}
		fx.st.fail = nil
	}
	id := fx.backupOf(t, "h1", "h1", mark, a)
	fx.restored(t, id, a)
	fx.pruneAll(t, func() { fx.restored(t, id, a) })
	fx.verify(t, false)
}

// answers is what the store says of a pack during a run: in the listing, to a
// question before the read, to the read, and to a question after the read.
type answers struct {
	listed, before, read, after bool
}

// follow has the store hold the pack name, whose bytes are data, as says tells. The
// run asks for a pack once, so one that it asked for before the read stays as read. The
// function it returns settles the pack and reports whether the store holds it.
func (fx *fixture) follow(name string, data []byte, says answers) (settle func() (held bool)) {
	hold := func(held bool) {
		if held {
			fx.mem.Replace(name, data)
		} else {
			fx.mem.Delete(name)
		}
	}
	asked, last := false, says.before
	fx.st.hide = map[string]bool{name: !says.listed}
	if says.listed {
		fx.st.stale = append(fx.st.stale, name)
	}
	hold(last)
	fx.st.fail = func(op, object string) error {
		switch {
		case op == "get" && object == name:
			hold(says.read)
			last = says.after
			if asked {
				last = says.read
			}
		case op == "exists" && object == name:
			asked = true
			hold(last)
		case op == "put":
			hold(last)
		}
		return nil
	}
	return func() bool {
		hold(last)
		return last
	}
}

// TestConfirmingReadFindsPack checks what a run does when the store answers that it
// holds no pack of a chunk in use, and a read then finds one. When the read of the pack
// with the other copy fails, the run returns that error and changes nothing.
func TestConfirmingReadFindsPack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dry, damaged, otherDown bool
		want                    error
	}{
		"good":                             {},
		"good, other copy cannot be read":  {otherDown: true, want: errDown},
		"damaged":                          {damaged: true, want: ErrNoGoodCopy},
		"damaged, other copy not readable": {damaged: true, otherDown: true, want: errDown},
		"dry run":                          {dry: true, want: ErrNoGoodCopy},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			small := content(5, 2<<10)
			a := map[string][]byte{"a": small}
			fx := newFixture(t)
			_, _, others, packs := fx.twoCopies(t, small)
			kept := fx.backupOf(t, "h1", "h1", t0, a)
			if tc.damaged {
				fx.damage(t, packs)
			}
			packName := fx.r.Layout().Name(repo.KindPack, packs[0])
			otherName := fx.r.Layout().Name(repo.KindPack, others[0])
			fx.loseListed(t, map[seal.ID]bool{others[0]: true})
			held := fx.lose(t, map[seal.ID]bool{packs[0]: true})
			fx.st.stale = append(fx.st.stale, packName)
			before := contents(fx.mem)
			reads := 0
			fx.st.fail = func(op, object string) error {
				if op != "get" {
					return nil
				}
				switch object {
				case packName:
					reads++
					fx.mem.Replace(packName, held[packName])
				case otherName:
					reads++
					if tc.otherDown {
						return errDown
					}
				}
				return nil
			}

			_, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{DryRun: tc.dry, Now: func() time.Time { return mark }})
			fx.st.fail, fx.st.stale = nil, nil
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if got, err := fx.r.Condemned(ctx); err != nil || got[packs[0]] {
					t.Fatalf("marked packs %v, %v; want none of the pack that was read", got, err)
				}
				fx.restored(t, kept, a)
				fx.pruneAll(t, func() { fx.restored(t, kept, a) })
				return
			}
			assertPruneError(t, err, tc.want)
			if tc.dry && (reads != 0 || !maps.Equal(contents(fx.mem), before)) {
				t.Fatalf("a dry run read a pack %d times or changed the store", reads)
			}
			fx.mem.Delete(packName)
			if tc.otherDown {
				sameContents(t, before, contents(fx.mem))
			}
			fx.onlyMarksAdded(t, before)
		})
	}
}

// TestOrdersOfAnswers prunes with every order of answers about one pack of a chunk
// that the kept snapshot uses, and each state of the pack that holds the other copy.
// The first pack also holds a chunk that nothing uses. A run stops only when the store
// holds no good copy, and removes nothing then. Otherwise the kept snapshot restores
// after the run and after the later ones, and the drops, the missing packs and the
// unused bytes are those of the last answer about the pack.
func TestOrdersOfAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	a, older := map[string][]byte{"a": small}, map[string][]byte{"c": fileC}
	fx := newFixture(t)
	old := fx.backupOf(t, "h1", "h1", t0, older)
	var packs, others []seal.ID
	fx.hook.on = "/packs/"
	fx.hook.before = func() {
		_, others = fx.stopped(t, "h3", map[string][]byte{"a": small, "d": content(7, 1<<10)})
	}
	_, packs = fx.stopped(t, "h2", map[string][]byte{"a": small, "b": content(6, 1<<10)})
	kept := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
	if len(packs) != 1 || len(others) != 1 || packs[0] == others[0] {
		t.Fatalf("packs %v and %v, want one each", packs, others)
	}
	pack, other := packs[0], others[0]
	packName := fx.r.Layout().Name(repo.KindPack, pack)
	live := fx.chunksOf(t, kept)
	// unused returns how many entries the indexes have for the chunks of pack id that
	// nothing uses, and the bytes of these.
	unused := func(t *testing.T, id seal.ID) (n int, size int64) {
		t.Helper()
		for _, e := range fx.indexed(t, id) {
			if !live[e.Chunk] {
				n++
				size += int64(e.Length)
			}
		}
		return n, size
	}
	packUnused, packBytes := unused(t, pack)
	_, otherBytes := unused(t, other)
	if packUnused == 0 || otherBytes == 0 {
		t.Fatal("a pack has no unused chunk")
	}
	start := contents(fx.mem)

	const sound, beside, damaged, gone = "sound", "beside a damaged chunk", "damaged", "gone"
	for name, says := range map[string]answers{
		"listed, held, read":               {listed: true, before: true, read: true, after: true},
		"listed, held, gone when read":     {listed: true, before: true},
		"listed, not held, read":           {listed: true, read: true, after: true},
		"listed, not held, not read":       {listed: true},
		"not listed, held, read":           {before: true, read: true, after: true},
		"not listed, held, gone when read": {before: true},
		"not listed, read, then not held":  {before: true, read: true},
		"not listed, not held, read":       {read: true, after: true},
		"not listed, not held, not read":   {},
	} {
		for _, state := range []string{sound, beside, damaged, gone} {
			for _, marked := range []bool{false, true} {
				label := name + "/other copy " + state
				if marked {
					label += ", marked past grace"
				}
				t.Run(label, func(t *testing.T) {
					fx.st.fail, fx.st.hide, fx.st.stale = nil, nil, nil
					for object := range contents(fx.mem) {
						fx.mem.Delete(object)
					}
					for object, data := range start {
						fx.mem.Replace(object, []byte(data))
					}
					switch state {
					case beside:
						fx.damageLast(t, other, live)
					case damaged:
						fx.damage(t, others)
					case gone:
						fx.loseListed(t, map[seal.ID]bool{other: true})
					}
					if marked {
						fx.markPacks(t, t0, packs)
					}
					before := contents(fx.mem)
					delete(before, packName)
					settle := fx.follow(packName, []byte(start[packName]), says)

					rep, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return sweep }})
					held := settle()
					fx.st.fail, fx.st.hide, fx.st.stale = nil, nil, nil
					// The run stops only when the read of the pack does not find it either.
					if !held && (state == gone || state == damaged) {
						assertPruneError(t, err, ErrNoGoodCopy)
						fx.mem.Delete(packName)
						fx.onlyMarksAdded(t, before)
						fx.restored(t, old, older)
						fx.mem.Replace(packName, []byte(start[packName]))
						fx.restored(t, kept, a)
						return
					}
					if err != nil {
						t.Fatalf("Run: %v", err)
					}
					fx.restored(t, kept, a)

					var missing []seal.ID
					var partial, dropped int
					var bytesUnused int64
					if state == gone {
						missing = append(missing, other)
					} else {
						partial, bytesUnused = 1, otherBytes
					}
					if !held {
						missing = append(missing, pack)
						if marked {
							dropped = packUnused
						}
					} else {
						partial, bytesUnused = partial+1, bytesUnused+packBytes
					}
					slices.SortFunc(missing, func(a, b seal.ID) int { return bytes.Compare(a[:], b[:]) })
					if !slices.Equal(rep.Missing, missing) || rep.Dropped != dropped {
						t.Fatalf("missing %v, %d dropped; want %v and %d", rep.Missing, rep.Dropped, missing, dropped)
					}
					if rep.Partial != partial || rep.UnusedBytes != bytesUnused {
						t.Fatalf("%d packs with %d unused bytes, want %d with %d", rep.Partial, rep.UnusedBytes, partial, bytesUnused)
					}
					if n, _ := unused(t, pack); n != packUnused-dropped {
						t.Fatalf("the indexes name %d unused chunks of the pack, want %d", n, packUnused-dropped)
					}
					for i := range 2 {
						fx.run(t, Policy{Last: 1}, sweep.Add(time.Duration(i+1)*2*DefaultGrace))
						fx.restored(t, kept, a)
					}
				})
			}
		}
	}
}
