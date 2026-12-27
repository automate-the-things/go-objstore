// Package index merges the entries of a repository's index objects. It is
// internal, so only the backup module can put entries into an index.
package index

import (
	"slices"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// Entry locates a chunk: the pack holding it, the offset and length of its
// sealed blob in the pack, and the size of the chunk once opened.
type Entry struct {
	Chunk  seal.ID
	Pack   seal.ID
	Offset uint64
	Length uint32
	Plain  uint32
}

// Index maps chunk IDs to their entries.
//
// It keeps every copy of a chunk that the index objects name, because a limit
// could drop the only good one. The added memory is bounded by what is stored:
// less than 300 bytes for each entry that names one more copy of a chunk, and
// none for a chunk with one copy or for the same entry in two index objects.
type Index struct {
	marked map[seal.ID]bool
	m      map[seal.ID]Entry
	// more holds the entries of a chunk after the one in m, best first.
	more map[seal.ID][]Entry
}

// New returns an empty index that ranks a copy in a pack that is not in marked
// before one that is. The caller must not change marked afterwards: the order
// of the copies depends on it.
func New(marked map[seal.ID]bool) *Index {
	return &Index{marked: marked, m: map[seal.ID]Entry{}, more: map[seal.ID][]Entry{}}
}

// Merge adds the entries of one index object. Of two copies of a chunk that are
// both marked, or both not, the one added first ranks first.
func (ix *Index) Merge(entries []Entry) {
	for _, e := range entries {
		cur, dup := ix.m[e.Chunk]
		if !dup {
			ix.m[e.Chunk] = e
			continue
		}
		others := ix.more[e.Chunk]
		if e == cur || slices.Contains(others, e) {
			continue
		}
		at := len(others)
		if !ix.marked[e.Pack] {
			if ix.marked[cur.Pack] {
				// Every other copy is marked too, and was added after cur.
				ix.m[e.Chunk] = e
				e, at = cur, 0
			} else if i := slices.IndexFunc(others, func(o Entry) bool { return ix.marked[o.Pack] }); i >= 0 {
				at = i
			}
		}
		ix.more[e.Chunk] = slices.Insert(others, at, e)
	}
}

// Lookup returns the best entry for the chunk, if the index has it.
func (ix *Index) Lookup(id seal.ID) (Entry, bool) {
	e, ok := ix.m[id]
	return e, ok
}

// Copies returns every entry for the chunk, best first: the one Lookup returns,
// then the others. It is empty when the index does not have the chunk.
func (ix *Index) Copies(id seal.ID) []Entry {
	e, ok := ix.m[id]
	if !ok {
		return nil
	}
	return append([]Entry{e}, ix.more[id]...)
}

// Len returns the number of chunks the index holds.
func (ix *Index) Len() int {
	return len(ix.m)
}
