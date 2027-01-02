package repo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/jeremyhahn/go-objstore/backup/internal/conv"
	"github.com/jeremyhahn/go-objstore/backup/pkg/internal/index"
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

// Index maps chunk IDs to their entries, as LoadIndex read them. The zero Index
// is empty.
type Index struct {
	ix index.Index
}

// Lookup returns the best entry for the chunk, if the index has it.
func (ix *Index) Lookup(id seal.ID) (Entry, bool) {
	return ix.ix.Lookup(id)
}

// Copies returns every entry for the chunk, best first: the one Lookup returns,
// then those to try when it is damaged. It is empty when the index does not have
// the chunk.
func (ix *Index) Copies(id seal.ID) []Entry {
	return ix.ix.Copies(id)
}

// Len returns the number of chunks the index holds.
func (ix *Index) Len() int {
	return ix.ix.Len()
}

// LoadIndex reads every index object and merges them. When two objects list
// the same chunk, a pack that no mark names wins over one that a mark names,
// and then the first object in name order wins. A backup stores the chunks of a
// marked pack again, so the lookup leads to the new copy. Copies lists the
// others, for a damaged pack that no mark names.
//
// The marks are read before the indexes. A prune run removes a mark only after
// it has replaced the indexes, so a mark that is gone is not needed. A mark
// that does not open, or an object under marks/ that has no mark's name, is
// passed over too: a mark only ranks copies, every chunk is authenticated when it
// is read, and a restore must not fail for it.
func (r *Repository) LoadIndex(ctx context.Context) (*Index, error) {
	marked, err := r.markedPacks(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := r.listIDs(ctx, "read index", KindIndex)
	if err != nil {
		return nil, err
	}
	ix := &Index{ix: *index.New(marked)}
	for _, id := range ids {
		entries, err := r.ReadIndex(ctx, id)
		if err != nil {
			return nil, err
		}
		ix.ix.Merge(entries)
	}
	return ix, nil
}

// markedPacks returns every pack named by a mark that opens, to rank the copies
// of a chunk. Read it before the indexes, as LoadIndex does. A run
// that writes or removes packs needs Condemned, which passes over no mark.
func (r *Repository) markedPacks(ctx context.Context) (map[seal.ID]bool, error) {
	ids, err := r.ListMarks(ctx)
	if err != nil && !errors.Is(err, ErrMalformedName) {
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
// chunk listed twice keeps its first entry. Writing an empty index, or an entry
// too short for a sealed chunk, fails with ErrInvalidOptions.
func (r *Repository) WriteIndex(ctx context.Context, entries []Entry) (seal.ID, error) {
	const op = "write index"
	if len(entries) == 0 {
		return seal.ID{}, newError(op, "", ErrInvalidOptions, nil)
	}
	for _, e := range entries {
		if !holdsSealed(e) {
			return seal.ID{}, newError(op, r.layout.Name(KindPack, e.Pack), ErrInvalidOptions, nil)
		}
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

// holdsSealed reports whether e is long enough for a sealed chunk. A sealed
// chunk is never shorter than seal.Overhead, whatever wrote it.
func holdsSealed(e Entry) bool {
	return e.Length >= uint32(seal.Overhead)
}

// decodeIndex parses an index object's plaintext and checks that its
// entries are sorted with no chunk twice, and that each is long enough for a
// sealed chunk. It reads version 1 indexes too.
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
		if !holdsSealed(e) {
			return nil, false
		}
		if size == indexEntrySizeV1 {
			e.Plain = e.Length - uint32(seal.Overhead)
		} else {
			e.Plain = binary.BigEndian.Uint32(rest[2*seal.IDSize+12:])
		}
		if k := len(entries); k > 0 && bytes.Compare(entries[k-1].Chunk[:], e.Chunk[:]) >= 0 {
			return nil, false
		}
		entries = append(entries, e)
	}
	return entries, true
}
