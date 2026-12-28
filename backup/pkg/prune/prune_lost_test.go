package prune

import (
	"bytes"
	"context"
	"maps"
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
// uses, and the read of the first one fails. The other one gets its mark.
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

	_, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
	assertPruneError(t, err, ErrRepository, errDown)
	if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, map[seal.ID]bool{last: true}) {
		t.Fatalf("marked packs %v, %v; want %s", got, err, last)
	}
}
