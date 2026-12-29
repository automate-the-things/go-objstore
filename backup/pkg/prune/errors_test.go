package prune

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

func failOn(op, part string) func(string, string) error {
	return func(o, name string) error {
		if o == op && strings.Contains(name, part) {
			return errDown
		}
		return nil
	}
}

func TestOpenErrors(t *testing.T) {
	ctx := context.Background()
	_, err := Open(ctx, nil, prefix, passphrase(t))
	assertPruneError(t, err, ErrInvalidOptions)
	_, err = Open(ctx, store.NewMemory(), prefix, passphrase(t))
	assertPruneError(t, err, ErrRepository, repo.ErrNoRepository)
}

func TestRunErrors(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	fx.three(t)
	opts := Options{Now: func() time.Time { return mark }}
	pol := Policy{Last: 2}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := fx.pr.Run(canceled, pol, opts)
	assertPruneError(t, err, ErrCanceled)
	_, err = fx.pr.Run(ctx, Policy{Last: -1}, opts)
	assertPruneError(t, err, ErrInvalidOptions)
	_, err = fx.pr.Run(ctx, pol, Options{Grace: -time.Second})
	assertPruneError(t, err, ErrInvalidOptions)

	before := contents(fx.mem)
	for name, fail := range map[string]func(string, string) error{
		"list marks":     failOn("list", "/marks/"),
		"list snapshots": failOn("list", "/snapshots/"),
		"list indexes":   failOn("list", "/index/"),
		"list packs":     failOn("list", "/packs/"),
		"read snapshot":  failOn("get", "/snapshots/"),
		"read index":     failOn("get", "/index/"),
		"write index":    failOn("put", "/index/"),
	} {
		t.Run(name, func(t *testing.T) {
			fx.st.fail = fail
			defer func() { fx.st.fail = nil }()
			_, err := fx.pr.Run(ctx, pol, opts)
			e := assertPruneError(t, err, ErrRepository, errDown)
			if e.Op != name {
				t.Fatalf("op %q, want %q", e.Op, name)
			}
			sameContents(t, before, contents(fx.mem))
		})
	}

	// A failed mark write stops the run before anything is removed.
	fx.st.fail = failOn("put", "/marks/")
	_, err = fx.pr.Run(ctx, pol, opts)
	assertPruneError(t, err, ErrRepository, errDown)
	fx.st.fail = nil
	if fx.st.removes != 0 {
		t.Fatalf("%d removals", fx.st.removes)
	}

	// Cancellation part way is reported as such.
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fx.st.fail = func(op, name string) error {
		if op == "remove" {
			cancel()
		}
		return nil
	}
	_, err = fx.pr.Run(cctx, pol, opts)
	assertPruneError(t, err, ErrCanceled)
	fx.st.fail = nil
}

// TestNoGoodCopyWithoutMark has the write of the mark fail when a run stops because
// no copy of a chunk that the kept snapshot uses is left. The error still names the
// packs and matches ErrNoGoodCopy, and it holds the failure of the mark. When a pack
// could not be read, it holds that error instead, and the run writes no mark.
func TestNoGoodCopyWithoutMark(t *testing.T) {
	t.Parallel()
	errMark := errors.New("mark refused")
	for name, tc := range map[string]struct {
		// lose is set when the packs are gone before the run starts.
		lose   bool
		first  error
		wanted error
	}{
		"not stored":              {lose: true, first: store.ErrNotFound, wanted: errMark},
		"gone when read":          {first: store.ErrNotFound, wanted: errMark},
		"not stored, read failed": {lose: true, first: errDown, wanted: errDown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			small := content(5, 2<<10)
			fx := newFixture(t)
			_, _, packs1, packs2 := fx.twoCopies(t, small)
			fx.backupOf(t, "h1", "h1", t0, map[string][]byte{"a": small})
			if tc.lose {
				fx.lose(t, map[seal.ID]bool{packs1[0]: true, packs2[0]: true})
			}
			fx.failGet(map[seal.ID]error{packs1[0]: tc.first, packs2[0]: store.ErrNotFound})
			get := fx.st.fail
			fx.st.fail = func(op, name string) error {
				if op == "put" && strings.Contains(name, "/marks/") {
					return errMark
				}
				return get(op, name)
			}
			before := contents(fx.mem)

			_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
			e := assertPruneError(t, err, ErrNoGoodCopy, ErrRepository, tc.wanted)
			if tc.wanted != errMark && errors.Is(err, errMark) {
				t.Fatalf("error %v; want no write of a mark", err)
			}
			for _, id := range []seal.ID{packs1[0], packs2[0]} {
				if n := fx.r.Layout().Name(repo.KindPack, id); !strings.Contains(e.Object, n) {
					t.Fatalf("error %v does not name the pack %s", e, n)
				}
			}
			sameContents(t, before, contents(fx.mem))
		})
	}
}

// TestExistsFailsAfterRead has a listed pack go as the run reads it, while the listing
// leaves out the pack of the other copy. The run asks the store for that pack only
// after the reads, and the store does not answer. The run returns that error and
// changes nothing. Once the store answers, the next run marks the pack that is gone.
func TestExistsFailsAfterRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := map[string][]byte{"a": content(5, 2<<10)}
	fx := newFixture(t)
	_, _, gone, other := fx.twoCopies(t, a["a"])
	id := fx.backupOf(t, "h1", "h1", t0, a)
	otherName := fx.r.Layout().Name(repo.KindPack, other[0])
	fx.st.hide = map[string]bool{otherName: true}
	fx.failGet(map[seal.ID]error{gone[0]: store.ErrNotFound})
	get, exists := fx.st.fail, failOn("exists", otherName)
	fx.st.fail = func(op, name string) error {
		if err := get(op, name); err != nil {
			return err
		}
		return exists(op, name)
	}
	before := contents(fx.mem)

	opts := Options{Now: func() time.Time { return mark }}
	_, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
	if e := assertPruneError(t, err, ErrRepository, errDown); e.Op != "check pack" {
		t.Fatalf("op %q, want the check of a pack", e.Op)
	}
	sameContents(t, before, contents(fx.mem))

	fx.st.fail = get
	fx.run(t, Policy{Last: 1}, mark)
	if got, err := fx.r.Condemned(ctx); err != nil || !got[gone[0]] {
		t.Fatalf("marked packs %v, %v; want %s", got, err, gone[0])
	}
	fx.restored(t, id, a)
}

// TestRemoveFailed has the delete of the first object of a kind fail. A server can
// answer a failed read with not found, as an older REST server does when its backend
// is down, so every later read and existence check of the object says that it is
// gone. The run stops at that delete with its error and removes nothing after it,
// whether the store still holds the object or not. The next run completes the work.
func TestRemoveFailed(t *testing.T) {
	t.Parallel()
	for _, kind := range []repo.Kind{repo.KindSnapshot, repo.KindIndex, repo.KindPack, repo.KindMark} {
		for state, held := range map[string]bool{"held": true, "gone": false} {
			t.Run(kindName(kind)+" "+state, func(t *testing.T) {
				t.Parallel()
				fx := newFixture(t)
				_, s2, s3 := fx.three(t)
				refused, after := "", 0
				fx.st.fail = func(op, name string) error {
					switch {
					case refused != "" && op == "remove":
						after++
						return nil
					case refused != "" && name == refused:
						return store.ErrNotFound
					case op != "remove" || !strings.HasPrefix(name, fx.r.Layout().Dir(kind)):
						return nil
					}
					refused = name
					if !held {
						fx.mem.Delete(name)
					}
					return errDown
				}

				// The first run removes a snapshot and indexes, the second one the
				// pack and the mark of the first.
				var (
					err error
					now time.Time
				)
				for _, now = range []time.Time{mark, sweep} {
					if _, err = fx.pr.Run(t.Context(), Policy{Last: 2}, Options{Now: func() time.Time { return now }}); err != nil {
						break
					}
				}
				if refused == "" {
					t.Fatalf("no %s to remove", kindName(kind))
				}
				if e := assertPruneError(t, err, ErrRepository, errDown); e.Op != "remove "+kindName(kind) || e.Object != refused {
					t.Fatalf("error %v, want the delete of %s", e, refused)
				}
				if after != 0 {
					t.Fatalf("%d removals after the delete of %s failed", after, refused)
				}

				fx.st.fail = nil
				fx.run(t, Policy{Last: 2}, now)
				if _, err := fx.mem.Get(t.Context(), refused); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("read of %s after the next run: %v, want it gone", refused, err)
				}
				fx.restored(t, s2, map[string][]byte{"b": fileB})
				fx.restored(t, s3, map[string][]byte{"b": fileB, "c": fileC})
			})
		}
	}
}

// TestRemoveGonePack removes an expired pack that the listing still shows and the
// store does not hold. The store answers the delete with ErrNotFound, and the run
// goes on.
func TestRemoveGonePack(t *testing.T) {
	t.Parallel()
	c := map[string][]byte{"c": fileC}
	fx := newFixture(t)
	id := fx.backup(t, t0, c)
	_, packs := fx.stopped(t, "h1", map[string][]byte{"a": content(5, 2<<10)})
	fx.run(t, Policy{Last: 1}, mark)
	fx.loseListed(t, map[seal.ID]bool{packs[0]: true})
	if rep := fx.run(t, Policy{Last: 1}, sweep); len(rep.Removed) != 1 || rep.Removed[0] != packs[0] {
		t.Fatalf("removed %v; want %s", rep.Removed, packs[0])
	}
	fx.st.stale = nil
	fx.restored(t, id, c)
	fx.verify(t, false)
}

func TestCorruptRepository(t *testing.T) {
	ctx := context.Background()
	opts := Options{Now: func() time.Time { return mark }}
	pol := Policy{Last: 2}
	for name, tc := range map[string]struct {
		damage func(fx *fixture)
		want   error
	}{
		"snapshot": {func(fx *fixture) {
			ids, _ := fx.r.ListSnapshots(ctx)
			fx.mem.Replace(fx.r.Layout().Name(repo.KindSnapshot, ids[0]), []byte("x"))
		}, ErrCorrupt},
		"mark": {func(fx *fixture) {
			fx.mem.Replace(fx.r.Layout().Dir(repo.KindMark)+"stray", []byte("x"))
		}, ErrCorrupt},
		"sealed mark": {func(fx *fixture) {
			ids, _ := fx.r.ListMarks(ctx)
			fx.mem.Replace(fx.r.Layout().Name(repo.KindMark, ids[0]), []byte("x"))
		}, ErrCorrupt},
		"no index": {func(fx *fixture) {
			ids, _ := fx.r.ListIndexes(ctx)
			for _, id := range ids {
				fx.mem.Delete(fx.r.Layout().Name(repo.KindIndex, id))
			}
		}, ErrUnindexed},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			fx.three(t)
			fx.run(t, Policy{Last: 3}, t0.Add(150*time.Minute))
			tc.damage(fx)
			before := contents(fx.mem)
			_, err := fx.pr.Run(ctx, pol, opts)
			assertPruneError(t, err, tc.want)
			sameContents(t, before, contents(fx.mem))
		})
	}
}

// TestOrphanPack removes a pack that no index names, such as one an
// interrupted backup left, once it has been marked for the grace period.
func TestOrphanPack(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	fx.backup(t, t0, map[string][]byte{"b": fileB})
	data := []byte("a chunk no index maps")
	id, err := fx.r.ChunkID(data)
	if err != nil {
		t.Fatalf("ChunkID: %v", err)
	}
	p := fx.r.NewPacker()
	if err := p.Add(ctx, id, data); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	orphan := p.Entries()[0]
	if rep := fx.run(t, Policy{Last: 1}, mark); rep.Marked != 1 || len(rep.Removed) != 0 {
		t.Fatalf("mark %+v", rep)
	}
	rep := fx.run(t, Policy{Last: 1}, sweep)
	if len(rep.Removed) != 1 || rep.Removed[0] != orphan.Pack || rep.RemovedBytes != int64(orphan.Length) {
		t.Fatalf("sweep %+v", rep)
	}
	fx.verify(t, false)
}

func TestErrorMessage(t *testing.T) {
	e := newError("remove pack", "r/packs/ab/abc", ErrRepository, errDown)
	if got := e.Error(); got != "prune remove pack r/packs/ab/abc: prune: repository failure: backend down" {
		t.Fatalf("Error() = %q", got)
	}
	if got := newError("apply policy", "", ErrKeepsNothing, nil).Error(); got != "prune apply policy: prune: policy keeps no snapshot" {
		t.Fatalf("Error() = %q", got)
	}
	if !errors.Is(fromRepo("x", context.DeadlineExceeded), ErrCanceled) {
		t.Fatal("deadline is not ErrCanceled")
	}
	if kindName(repo.KindMark) != "mark" || kindName(repo.KindPack) != "pack" {
		t.Fatal("kind names")
	}
}
