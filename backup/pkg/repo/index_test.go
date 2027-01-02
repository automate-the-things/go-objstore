package repo

import (
	"bytes"
	"context"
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
	if _, err := r.WriteMark(ctx, &Mark{Time: at, Packs: []Marked{{Pack: first, Since: at}}}); err != nil {
		t.Fatalf("WriteMark: %v", err)
	}
	want("first marked", second)

	// A mark that does not open is passed over.
	bad, err := r.putSealed(ctx, "test", KindMark, []byte("x"))
	if err != nil {
		t.Fatalf("putSealed: %v", err)
	}
	want("unreadable mark", second)
	st.Delete(r.Layout().Name(KindMark, bad))

	// So is an object that has no mark's name, but not by a backup, which reads
	// the marks with Condemned.
	stray := r.Layout().Dir(KindMark) + "README"
	st.Replace(stray, []byte("x"))
	want("malformed mark name", second)
	_, err = r.Condemned(ctx)
	assertRepoError(t, err, ErrMalformedName)
	st.Delete(stray)

	if _, err := r.WriteMark(ctx, &Mark{Time: at, Packs: []Marked{{Pack: second, Since: at}}}); err != nil {
		t.Fatalf("WriteMark: %v", err)
	}
	want("both marked", first)

	fr := *r
	fr.st = &faulty{Store: st, fail: failOn("list", "/marks/")}
	_, err = fr.LoadIndex(ctx)
	assertRepoError(t, err, ErrStorage)
}

// TestWriteMarkAddsNothing checks that a new mark names only the packs it is
// given, each with the time it is given, also when a stored mark names more and
// gives an earlier time. A copy would bring back a grace period that is over.
func TestWriteMarkAddsNothing(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	r, st := newRepo(t)
	unused, bad := seal.ID{2}, seal.ID{1}
	old, err := r.WriteMark(ctx, &Mark{Time: at, Packs: []Marked{
		{Pack: bad, Since: at.Add(-2 * time.Hour)}, {Pack: unused, Since: at.Add(-2 * time.Hour)},
	}})
	if err != nil {
		t.Fatalf("WriteMark: %v", err)
	}
	if _, err := r.WriteMark(ctx, &Mark{Time: at, Packs: []Marked{{Pack: bad, Since: at}}}); err != nil {
		t.Fatalf("WriteMark: %v", err)
	}
	st.Delete(r.Layout().Name(KindMark, old))
	ids, err := r.ListMarks(ctx)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ListMarks = %v, %v; want one", ids, err)
	}
	m, err := r.ReadMark(ctx, ids[0])
	if err != nil || !m.Time.Equal(at) || len(m.Packs) != 1 || m.Packs[0].Pack != bad || !m.Packs[0].Since.Equal(at) {
		t.Fatalf("ReadMark = %+v, %v; want pack %s since %v only", m, err, bad, at)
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
