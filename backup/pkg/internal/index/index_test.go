package index

import (
	"slices"
	"testing"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// TestCopies merges entries for one chunk. Copies lists each once, those in
// packs that no mark names first, and then in the order they were added.
func TestCopies(t *testing.T) {
	chunk := seal.ID{1}
	in := func(pack byte) Entry { return Entry{Chunk: chunk, Pack: seal.ID{pack}, Length: uint32(seal.Overhead)} }
	ix := New(map[seal.ID]bool{{1}: true, {2}: true, {5}: true})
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
			ix.Merge([]Entry{in(p)})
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
