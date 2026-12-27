package repo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/jeremyhahn/go-objstore/backup/internal/conv"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// An index object maps chunk IDs to where they are stored. Each backup run
// that stores new chunks writes one, and loading the index merges them all.
// Its plaintext is
//
//	version (1) | count (4) | count × (chunk ID (32) | pack ID (32) | offset (8) | length (4) | plain size (4))
//
// with the entries sorted by chunk ID and no ID twice. The last three fields
// are those of the pack's trailer. Version 1 has no plain size: it was only
// written with uncompressed chunks, whose plain size is the length less
// seal.Overhead. Version 2 is the only one written. The index is sealed with
// the index subkey, and its ID is the object ID of the plaintext.

const (
	indexVersion     = 2
	indexEntrySize   = 2*seal.IDSize + 8 + 4 + 4
	indexHeader      = 1 + 4
	indexVersion1    = 1
	indexEntrySizeV1 = 2*seal.IDSize + 8 + 4
)

// Index maps chunk IDs to their entries. The zero Index is empty.
//
// It keeps every copy of a chunk that the index objects name, because a limit
// could drop the only good one. The added memory is bounded by what is stored:
// less than 300 bytes for each entry that names one more copy of a chunk, and
// none for a chunk with one copy or for the same entry in two index objects.
type Index struct {
	m map[seal.ID]Entry
	// more holds the entries of a chunk after the one in m, best first.
	more map[seal.ID][]Entry
}

// Merge adds the entries of one index object. For a chunk the index already
// has, a pack that is not in marked ranks before one that is, and otherwise the
// entry added first does.
func (ix *Index) Merge(entries []Entry, marked map[seal.ID]bool) {
	if ix.m == nil {
		ix.m = make(map[seal.ID]Entry, len(entries))
	}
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
		if !marked[e.Pack] {
			if marked[cur.Pack] {
				// Every other copy is marked too, and was added after cur.
				ix.m[e.Chunk] = e
				e, at = cur, 0
			} else if i := slices.IndexFunc(others, func(o Entry) bool { return marked[o.Pack] }); i >= 0 {
				at = i
			}
		}
		if ix.more == nil {
			ix.more = make(map[seal.ID][]Entry)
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
// then those to try when it is damaged. It is empty when the index does not have
// the chunk.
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

// LoadIndex reads every index object and merges them. When two objects list
// the same chunk, a pack that no mark names wins over one that a mark names,
// and then the first object in name order wins. A backup marks a pack it finds
// damaged and stores the chunks again, so the lookup leads to the good copy.
// Copies lists the others, for a damaged pack that no mark names yet.
//
// The marks are read before the indexes. A prune run removes a mark only after
// it has replaced the indexes, so a mark that is gone is not needed. A mark
// that does not open is passed over too: it only ranks copies, every chunk is
// authenticated when it is read, and a restore must not fail for it.
func (r *Repository) LoadIndex(ctx context.Context) (*Index, error) {
	marked, err := r.MarkedPacks(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := r.listIDs(ctx, "read index", KindIndex)
	if err != nil {
		return nil, err
	}
	ix := &Index{}
	for _, id := range ids {
		entries, err := r.ReadIndex(ctx, id)
		if err != nil {
			return nil, err
		}
		ix.Merge(entries, marked)
	}
	return ix, nil
}

// MarkedPacks returns every pack named by a mark that opens, to rank the copies
// of a chunk with Merge. Read it before the indexes, as LoadIndex does. A run
// that writes or removes packs needs Condemned, which passes over no mark.
func (r *Repository) MarkedPacks(ctx context.Context) (map[seal.ID]bool, error) {
	ids, err := r.ListMarks(ctx)
	if err != nil {
		return nil, err
	}
	marked := map[seal.ID]bool{}
	for _, id := range ids {
		m, err := r.ReadMark(ctx, id)
		if errors.Is(err, ErrCorrupt) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, k := range m.Packs {
			marked[k.Pack] = true
		}
	}
	return marked, nil
}

// ListIndexes returns the IDs of every index object, in name order.
func (r *Repository) ListIndexes(ctx context.Context) ([]seal.ID, error) {
	return r.listIDs(ctx, "list indexes", KindIndex)
}

// ReadIndex reads and opens the index object with ID id and returns its
// entries, sorted by chunk ID.
func (r *Repository) ReadIndex(ctx context.Context, id seal.ID) ([]Entry, error) {
	const op = "read index"
	plain, err := r.getSealed(ctx, op, KindIndex, id)
	if err != nil {
		return nil, err
	}
	entries, ok := decodeIndex(plain)
	if !ok {
		return nil, newError(op, r.layout.Name(KindIndex, id), ErrCorrupt, nil)
	}
	return entries, nil
}

// WriteIndex writes an index object listing entries and returns its ID. A
// chunk listed twice keeps its first entry. Writing an empty index fails
// with ErrInvalidOptions.
func (r *Repository) WriteIndex(ctx context.Context, entries []Entry) (seal.ID, error) {
	const op = "write index"
	if len(entries) == 0 {
		return seal.ID{}, newError(op, "", ErrInvalidOptions, nil)
	}
	sorted := slices.Clone(entries)
	slices.SortStableFunc(sorted, func(a, b Entry) int { return bytes.Compare(a.Chunk[:], b.Chunk[:]) })
	sorted = slices.CompactFunc(sorted, func(a, b Entry) bool { return a.Chunk == b.Chunk })
	plain, err := encodeIndex(sorted)
	if err != nil {
		return seal.ID{}, newError(op, "", ErrInvalidOptions, err)
	}
	return r.putSealed(ctx, op, KindIndex, plain)
}

func encodeIndex(entries []Entry) ([]byte, error) {
	n, err := conv.Uint32(len(entries))
	if err != nil {
		return nil, err
	}
	b := make([]byte, 0, indexHeader+len(entries)*indexEntrySize)
	b = append(b, indexVersion)
	b = binary.BigEndian.AppendUint32(b, n)
	for _, e := range entries {
		b = append(b, e.Chunk[:]...)
		b = append(b, e.Pack[:]...)
		b = binary.BigEndian.AppendUint64(b, e.Offset)
		b = binary.BigEndian.AppendUint32(b, e.Length)
		b = binary.BigEndian.AppendUint32(b, e.Plain)
	}
	return b, nil
}

// decodeIndex parses an index object's plaintext and checks that its
// entries are sorted with no chunk twice. It reads version 1 indexes too.
func decodeIndex(b []byte) ([]Entry, bool) {
	if len(b) < indexHeader {
		return nil, false
	}
	var size int
	switch b[0] {
	case indexVersion:
		size = indexEntrySize
	case indexVersion1:
		size = indexEntrySizeV1
	default:
		return nil, false
	}
	n := uint64(binary.BigEndian.Uint32(b[1:]))
	if n == 0 || uint64(len(b)) != indexHeader+n*uint64(size) {
		return nil, false
	}
	entries := make([]Entry, 0, n)
	for rest := b[indexHeader:]; len(rest) > 0; rest = rest[size:] {
		var e Entry
		copy(e.Chunk[:], rest)
		copy(e.Pack[:], rest[seal.IDSize:])
		e.Offset = binary.BigEndian.Uint64(rest[2*seal.IDSize:])
		e.Length = binary.BigEndian.Uint32(rest[2*seal.IDSize+8:])
		switch {
		case size == indexEntrySize:
			e.Plain = binary.BigEndian.Uint32(rest[2*seal.IDSize+12:])
		case e.Length < uint32(seal.Overhead):
			return nil, false
		default:
			e.Plain = e.Length - uint32(seal.Overhead)
		}
		if k := len(entries); k > 0 && bytes.Compare(entries[k-1].Chunk[:], e.Chunk[:]) >= 0 {
			return nil, false
		}
		entries = append(entries, e)
	}
	return entries, true
}
