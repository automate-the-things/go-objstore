package restore

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/backup"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// hasProblem reports whether rep holds a fault matching sentinel on object.
func hasProblem(rep *Report, sentinel error, object string) bool {
	if rep == nil {
		return false
	}
	for _, p := range rep.Problems {
		if errors.Is(p, sentinel) && p.Object == object && p.Path == "" {
			return true
		}
	}
	return false
}

func TestVerifyClean(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	again, err := backup.Run(ctx, fx.r, fx.src, backup.Options{Host: "h"})
	if err != nil {
		t.Fatalf("backup.Run: %v", err)
	}
	packs, _ := fx.mem.List(ctx, prefix+"/packs/")
	rep, err := Verify(ctx, fx.r, VerifyOptions{})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if rep.Snapshots != 2 || rep.Indexes != 1 || rep.Packs != len(packs) || rep.Chunks < 64 ||
		rep.Files != 8 || rep.Bytes != 2*(64<<10+16) || len(rep.Problems) != 0 {
		t.Fatalf("report %+v", rep)
	}
	rep, err = Verify(ctx, fx.r, VerifyOptions{Snapshots: []seal.ID{again.Snapshot}})
	if err != nil || rep.Snapshots != 1 || rep.Files != 4 {
		t.Fatalf("Verify one = %+v, %v", rep, err)
	}
	missing := seal.ID{1}
	rep, err = Verify(ctx, fx.r, VerifyOptions{Snapshots: []seal.ID{missing}})
	if !errors.Is(err, ErrMissing) || !hasProblem(rep, ErrMissing, fx.r.Layout().Name(repo.KindSnapshot, missing)) {
		t.Fatalf("Verify missing = %v", err)
	}
}

func TestVerifyIndexMismatch(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	ids, err := fx.r.ListIndexes(ctx)
	if err != nil {
		t.Fatalf("ListIndexes: %v", err)
	}
	entries, err := fx.r.ReadIndex(ctx, ids[0])
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	length, plain := entries[0], entries[0]
	length.Length++
	plain.Plain++
	for name, wrong := range map[string]repo.Entry{"length": length, "plain size": plain} {
		id, err := fx.r.WriteIndex(ctx, []repo.Entry{wrong})
		if err != nil {
			t.Fatalf("%s: WriteIndex: %v", name, err)
		}
		rep, err := Verify(ctx, fx.r, VerifyOptions{})
		if !errors.Is(err, errMismatch) || !hasProblem(rep, ErrCorrupt, fx.r.Layout().Name(repo.KindIndex, id)) {
			t.Fatalf("%s: Verify = %v", name, err)
		}
	}
}

// TestVerifyAfterRepair damages or removes a pack and backs up again, which
// stores its chunks in a new pack. Verify reports the bad pack and still checks
// the size and digest of every file, with the good copies.
func TestVerifyAfterRepair(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		change func(fx *fixture, pack string)
		want   error
	}{
		"damaged": {func(fx *fixture, pack string) {
			data, _ := fx.mem.Get(ctx, pack)
			bad := bytes.Clone(data)
			bad[0] ^= 1
			fx.mem.Replace(pack, bad)
		}, ErrCorrupt},
		"missing": {func(fx *fixture, pack string) { fx.mem.Delete(pack) }, ErrMissing},
	} {
		t.Run(name, func(t *testing.T) {
			// The order of the two index IDs is random, and both are tried.
			seen := map[bool]bool{}
			for range 32 {
				fx := newFixture(t)
				old, err := fx.r.ListIndexes(ctx)
				if err != nil || len(old) != 1 {
					t.Fatalf("ListIndexes = %v, %v", old, err)
				}
				entries, err := fx.r.ReadIndex(ctx, old[0])
				if err != nil {
					t.Fatalf("ReadIndex: %v", err)
				}
				pack := entries[0].Pack
				object := fx.r.Layout().Name(repo.KindPack, pack)
				tc.change(fx, object)
				fx.markPacks(t, time.Now(), []seal.ID{pack})
				res, err := backup.Run(ctx, fx.r, fx.src, backup.Options{Host: "h"})
				if err != nil || res.Stats.ChunksNew == 0 {
					t.Fatalf("backup.Run = %+v, %v", res, err)
				}
				rep, err := Verify(ctx, fx.r, VerifyOptions{})
				if !errors.Is(err, tc.want) || len(rep.Problems) != 1 || !hasProblem(rep, tc.want, object) {
					t.Fatalf("Verify = %v, want only the bad pack", err)
				}
				if rep.Files != 8 || rep.Bytes != 2*(64<<10+16) {
					t.Fatalf("checked %d bytes of %d files, want all of them", rep.Bytes, rep.Files)
				}

				// A file whose recorded digest is wrong is found too.
				snap, err := fx.r.ReadSnapshot(ctx, res.Snapshot)
				if err != nil {
					t.Fatalf("ReadSnapshot: %v", err)
				}
				for i := range snap.Nodes {
					if snap.Nodes[i].Type == repo.NodeFile {
						snap.Nodes[i].SHA256 = strings.Repeat("0", 64)
					}
				}
				wrong, err := fx.r.WriteSnapshot(ctx, snap)
				if err != nil {
					t.Fatalf("WriteSnapshot: %v", err)
				}
				rep, err = Verify(ctx, fx.r, VerifyOptions{Snapshots: []seal.ID{wrong}})
				if !errors.Is(err, errDigest) || len(rep.Problems) != 5 {
					t.Fatalf("Verify = %v, want the bad pack and four digests", err)
				}
				if seen[bytes.Compare(old[0][:], res.Index[:]) < 0] = true; len(seen) == 2 {
					return
				}
			}
			t.Fatal("saw the indexes in one order only")
		})
	}
}

// TestVerifyUnreadableMark checks that Verify names each mark that does not
// open, which stops a backup and a prune, and still checks everything else.
// Restore does not need the marks.
func TestVerifyUnreadableMark(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	for i := range 3 {
		fx.markPacks(t, time.Now(), []seal.ID{{byte(i + 1)}})
	}
	marks, _ := fx.mem.List(ctx, prefix+"/marks/")
	if len(marks) != 3 {
		t.Fatalf("%d marks, want 3", len(marks))
	}
	clean, err := Verify(ctx, fx.r, VerifyOptions{})
	if err != nil {
		t.Fatalf("Verify with sound marks: %v", err)
	}
	fx.flip(marks[0], 0)
	fx.flip(marks[2], -1)
	if _, err := fx.r.Condemned(ctx); !errors.Is(err, repo.ErrCorrupt) {
		t.Fatalf("Condemned = %v, want the damaged mark", err)
	}

	rep, err := Verify(ctx, fx.r, VerifyOptions{})
	assertError(t, err, ErrCorrupt)
	if len(rep.Problems) != 2 || !hasProblem(rep, ErrCorrupt, marks[0]) || !hasProblem(rep, ErrCorrupt, marks[2]) {
		t.Fatalf("problems %v, want marks %s and %s", rep.Problems, marks[0], marks[2])
	}
	if rep.Packs != clean.Packs || rep.Chunks != clean.Chunks || rep.Files != clean.Files || rep.Bytes != clean.Bytes {
		t.Fatalf("report %+v, want the counts of %+v", rep, clean)
	}
	dst := t.TempDir()
	if _, err := Restore(ctx, fx.r, fx.id, dst, Options{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	sameTree(t, fx.src, dst)
}

// TestStrayMarkNames puts objects under marks/ whose names are not those of
// marks. Restore passes over them, and Verify reports each and checks the rest.
func TestStrayMarkNames(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	fx.markPacks(t, time.Now(), []seal.ID{{1}})
	clean, err := Verify(ctx, fx.r, VerifyOptions{})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	strays := []string{prefix + "/marks/README", prefix + "/marks/old/x"}
	for _, name := range strays {
		fx.mem.Replace(name, []byte("x"))
	}
	dst := t.TempDir()
	if _, err := Restore(ctx, fx.r, fx.id, dst, Options{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	sameTree(t, fx.src, dst)

	rep, err := Verify(ctx, fx.r, VerifyOptions{})
	assertError(t, err, ErrCorrupt, repo.ErrMalformedName)
	if len(rep.Problems) != 2 || !hasProblem(rep, ErrCorrupt, strays[0]) || !hasProblem(rep, ErrCorrupt, strays[1]) {
		t.Fatalf("problems %v, want %v", rep.Problems, strays)
	}
	if rep.Packs != clean.Packs || rep.Chunks != clean.Chunks || rep.Files != clean.Files || rep.Bytes != clean.Bytes {
		t.Fatalf("report %+v, want the counts of %+v", rep, clean)
	}

	// A backup writes, so it stops.
	if _, err := backup.Run(ctx, fx.r, fx.src, backup.Options{Host: "h"}); !errors.Is(err, repo.ErrMalformedName) {
		t.Fatalf("backup.Run = %v, want ErrMalformedName", err)
	}
}

// TestVerifyMarkErrors checks a mark that cannot be fetched. One that a prune
// removed after the listing is not a fault, and a store failure stops Verify.
func TestVerifyMarkErrors(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	fx.markPacks(t, time.Now(), []seal.ID{{1}})
	fx.st.fail = failOn("get", "/marks/")
	rep, err := Verify(ctx, fx.r, VerifyOptions{})
	assertError(t, err, ErrRepository, errDown)
	if len(rep.Problems) != 0 {
		t.Fatalf("problems %v, want none", rep.Problems)
	}

	fx.st.fail = func(op, name string) error {
		if op == "get" && strings.Contains(name, "/marks/") {
			fx.mem.Delete(name)
		}
		return nil
	}
	if _, err := Verify(ctx, fx.r, VerifyOptions{}); err != nil {
		t.Fatalf("Verify with a mark removed: %v", err)
	}
}

func TestVerifyErrors(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := Verify(canceled, fx.r, VerifyOptions{})
	assertError(t, err, ErrCanceled)

	packs, _ := fx.mem.List(ctx, prefix+"/packs/")
	var gets int
	for name, fail := range map[string]func(string, string) error{
		"list marks":     failOn("list", "/marks/"),
		"list indexes":   failOn("list", "/index/"),
		"list packs":     failOn("list", "/packs/"),
		"read index":     failOn("get", "/index/"),
		"read pack":      failOn("get", "/packs/"),
		"list snapshots": failOn("list", "/snapshots/"),
		"read file": func(op, name string) error {
			if op == "get" && strings.Contains(name, "/packs/") {
				if gets++; gets > len(packs) {
					return errDown
				}
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx.st.fail = fail
			defer func() { fx.st.fail = nil }()
			rep, err := Verify(ctx, fx.r, VerifyOptions{})
			assertError(t, err, ErrRepository, errDown)
			if rep == nil || len(rep.Problems) != 0 {
				t.Fatalf("report %+v", rep)
			}
		})
	}

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fx.st.fail = func(op, name string) error {
		if op == "get" && strings.Contains(name, "/packs/") {
			cancel()
		}
		return nil
	}
	_, err = Verify(cctx, fx.r, VerifyOptions{})
	assertError(t, err, ErrCanceled)
	fx.st.fail = nil

	// A stray object among the indexes stops Verify as a fault.
	fx.mem.Replace(prefix+"/index/stray", []byte("x"))
	rep, err := Verify(ctx, fx.r, VerifyOptions{})
	assertError(t, err, ErrCorrupt, repo.ErrMalformedName)
	if len(rep.Problems) != 1 {
		t.Fatalf("problems %v", rep.Problems)
	}
}

func TestVerifyOrphan(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	// A pack whose index was never written is named by no index.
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
	orphan := fx.r.Layout().Name(repo.KindPack, p.Entries()[0].Pack)
	rep, err := Verify(ctx, fx.r, VerifyOptions{})
	assertError(t, err, ErrOrphan)
	if len(rep.Problems) != 1 || !errors.Is(rep.Problems[0], ErrOrphan) || rep.Problems[0].Object != orphan {
		t.Fatalf("problems %v, want the orphan %s", rep.Problems, orphan)
	}

	// With an index unread, an orphan cannot be told apart and is not
	// reported.
	ids, _ := fx.r.ListIndexes(ctx)
	fx.mem.Replace(fx.r.Layout().Name(repo.KindIndex, ids[0]), []byte("x"))
	rep, _ = Verify(ctx, fx.r, VerifyOptions{})
	for _, e := range rep.Problems {
		if errors.Is(e, ErrOrphan) {
			t.Fatalf("orphan reported with an index unread: %v", e)
		}
	}
}
