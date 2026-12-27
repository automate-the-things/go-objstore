package repo

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// TestLoadIndexPrefersUnmarked stores the same chunks in two packs with an
// index each, and marks packs. The lookup leads to the pack no mark names,
// also when its index is the second in name order.
func TestLoadIndexPrefersUnmarked(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	r, st := newRepo(t)
	data, ids := chunks(t, r, 3, 300)
	_, a := pack(t, r, data[:2], ids[:2])
	_, b := pack(t, r, data[1:], ids[1:])
	idA, err := r.WriteIndex(ctx, a)
	if err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	idB, err := r.WriteIndex(ctx, b)
	if err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	first, second := a[0].Pack, b[0].Pack
	if bytes.Compare(idA[:], idB[:]) > 0 {
		first, second = second, first
	}
	want := func(step string, pack seal.ID) {
		t.Helper()
		for range 3 {
			ix, err := r.LoadIndex(ctx)
			if err != nil || ix.Len() != 3 {
				t.Fatalf("%s: LoadIndex: %v", step, err)
			}
			if e, _ := ix.Lookup(ids[1]); e.Pack != pack {
				t.Fatalf("%s: the chunk is in pack %s, want %s", step, e.Pack, pack)
			}
		}
	}
	want("no mark", first)
	if err := r.MarkDamaged(ctx, at, []seal.ID{first}); err != nil {
		t.Fatalf("MarkDamaged: %v", err)
	}
	want("first marked", second)

	// A mark that does not open is passed over.
	bad, err := r.putSealed(ctx, "test", KindMark, []byte("x"))
	if err != nil {
		t.Fatalf("putSealed: %v", err)
	}
	want("unreadable mark", second)
	st.Delete(r.Layout().Name(KindMark, bad))

	if err := r.MarkDamaged(ctx, at, []seal.ID{second}); err != nil {
		t.Fatalf("MarkDamaged: %v", err)
	}
	want("both marked", first)

	fr := *r
	fr.st = &faulty{Store: st, fail: failOn("list", "/marks/")}
	_, err = fr.LoadIndex(ctx)
	assertRepoError(t, err, ErrStorage)
	assertRepoError(t, fr.MarkDamaged(ctx, at, nil), ErrStorage)
}

// TestIndexCopies merges entries for one chunk. Copies lists each once, those in
// packs that no mark names first, and then in the order they were added.
func TestIndexCopies(t *testing.T) {
	chunk := seal.ID{1}
	in := func(pack byte) Entry { return Entry{Chunk: chunk, Pack: seal.ID{pack}, Length: uint32(seal.Overhead)} }
	marked := map[seal.ID]bool{{1}: true, {2}: true, {5}: true}
	var ix Index
	for i, step := range []struct{ add, want []byte }{
		{[]byte{1}, []byte{1}},
		{[]byte{1}, []byte{1}},
		{[]byte{2}, []byte{1, 2}},
		{[]byte{3}, []byte{3, 1, 2}},
		{[]byte{4}, []byte{3, 4, 1, 2}},
		{[]byte{5}, []byte{3, 4, 1, 2, 5}},
		{[]byte{1, 2, 3, 4, 5}, []byte{3, 4, 1, 2, 5}},
	} {
		for _, p := range step.add {
			ix.Merge([]Entry{in(p)}, marked)
		}
		var want []Entry
		for _, p := range step.want {
			want = append(want, in(p))
		}
		if got := ix.Copies(chunk); !slices.Equal(got, want) {
			t.Fatalf("step %d: Copies = %v, want packs %v", i, got, step.want)
		}
		if e, ok := ix.Lookup(chunk); !ok || e != want[0] || ix.Len() != 1 {
			t.Fatalf("step %d: Lookup = %v, %v with %d chunks, want pack %d", i, e, ok, ix.Len(), step.want[0])
		}
		if len(step.want) == 1 && len(ix.more) != 0 {
			t.Fatalf("step %d: the index holds %d chunks with more copies, want none", i, len(ix.more))
		}
	}
	if got := ix.Copies(seal.ID{9}); len(got) != 0 {
		t.Fatalf("Copies of an unknown chunk = %v", got)
	}
}

// TestMarkDamaged checks that the new mark also names the packs of the older
// marks, with the times the newest of them gives, and is dated after them all,
// whatever the clock says. Prune does not rely on that date: it reads every mark.
func TestMarkDamaged(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	r, _ := newRepo(t)
	old, kept, bad := seal.ID{3}, seal.ID{2}, seal.ID{1}
	for _, m := range []*Mark{
		{Time: at.Add(-time.Hour), Packs: []Marked{{Pack: old, Since: at.Add(-3 * time.Hour)}}},
		{Time: at, Packs: []Marked{{Pack: kept, Since: at.Add(-2 * time.Hour)}}},
	} {
		if _, err := r.WriteMark(ctx, m); err != nil {
			t.Fatalf("WriteMark: %v", err)
		}
	}
	if err := r.MarkDamaged(ctx, at.Add(-time.Minute), []seal.ID{bad}); err != nil {
		t.Fatalf("MarkDamaged: %v", err)
	}
	ids, err := r.ListMarks(ctx)
	if err != nil || len(ids) != 3 {
		t.Fatalf("ListMarks = %v, %v; want 3", ids, err)
	}
	var newest Mark
	for _, id := range ids {
		m, err := r.ReadMark(ctx, id)
		if err != nil {
			t.Fatalf("ReadMark: %v", err)
		}
		if m.Time.After(newest.Time) {
			newest = *m
		}
	}
	if !newest.Time.After(at) || len(newest.Packs) != 3 {
		t.Fatalf("newest mark %+v, want one after %v with 3 packs", newest, at)
	}
	for i, want := range []Marked{
		{Pack: bad, Since: newest.Time},
		{Pack: kept, Since: at.Add(-2 * time.Hour)},
		// The newest mark did not name it, so its grace period starts again.
		{Pack: old, Since: newest.Time},
	} {
		if got := newest.Packs[i]; got.Pack != want.Pack || !got.Since.Equal(want.Since) {
			t.Fatalf("pack %d is %+v, want %+v", i, got, want)
		}
	}
}

func TestListAndReadIndexes(t *testing.T) {
	ctx := context.Background()
	r, _ := newRepo(t)
	ids, err := r.ListIndexes(ctx)
	if err != nil || len(ids) != 0 {
		t.Fatalf("ListIndexes = %v, %v", ids, err)
	}
	e := Entry{Chunk: seal.ID{1}, Pack: seal.ID{2}, Length: uint32(seal.Overhead)}
	id, err := r.WriteIndex(ctx, []Entry{e})
	if err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	ids, err = r.ListIndexes(ctx)
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("ListIndexes = %v, %v", ids, err)
	}
	got, err := r.ReadIndex(ctx, id)
	if err != nil || len(got) != 1 || got[0] != e {
		t.Fatalf("ReadIndex = %v, %v", got, err)
	}
	_, err = r.ReadIndex(ctx, seal.ID{9})
	assertRepoError(t, err, ErrCorrupt)
}
