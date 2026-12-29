package repo

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/jeremyhahn/go-objstore/backup/internal/conv"
	"github.com/jeremyhahn/go-objstore/backup/pkg/internal/index"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// A pack is a run of sealed chunks followed by a sealed trailer that lists
// them, and the trailer's length:
//
//	blob 0 | blob 1 | ... | sealed trailer | trailer length (4, big-endian)
//
// Each blob is one chunk sealed as a pack object whose additional data binds
// the chunk ID. The trailer is sealed as a pack object whose additional data
// binds the pack ID, so a pack renamed to another's name does not open. The
// trailer's plaintext is
//
//	version (1) | count (4) | count × (chunk ID (32) | offset (8) | length (4) | plain size (4))
//
// with the blobs in order and contiguous from offset 0. The length is the
// sealed blob's, and the plain size is the chunk's once opened. Version 1 has
// no plain size: it was only written with uncompressed chunks, whose plain
// size is the length less seal.Overhead. Version 2 is the only one written.
//
// The pack ID is the object ID of the chunk IDs in order, so the same chunks
// always make a pack with the same ID. The blobs can differ in length between
// two such packs, because another version of the agent or of the compression
// library can compress the same chunk to another size.

const (
	trailerVersion     = 2
	trailerEntrySize   = seal.IDSize + 8 + 4 + 4
	trailerHeader      = 1 + 4
	trailerVersion1    = 1
	trailerEntrySizeV1 = seal.IDSize + 8 + 4
)

// Additional-data prefixes keep a chunk blob and a trailer from opening as
// each other.
const (
	adChunk   = 'c'
	adTrailer = 't'
)

func blobAD(chunk seal.ID) []byte {
	return append([]byte{adChunk}, chunk[:]...)
}

func trailerAD(pack seal.ID) []byte {
	return append([]byte{adTrailer}, pack[:]...)
}

// Entry locates a chunk: the pack holding it, the offset and length of its
// sealed blob in the pack, and the size of the chunk once opened.
type Entry = index.Entry

// Packer groups chunks into packs of about the repository's pack size and
// writes each pack once. It is not safe for concurrent use.
type Packer struct {
	r       *Repository
	buf     []byte
	pending []Entry
	held    map[seal.ID]bool
	entries []Entry
	written int
	reused  int
	avoid   map[seal.ID]bool

	// sound holds the trailer entries of the packs Reusable has checked.
	sound map[seal.ID][]Entry
}

// NewPacker returns a Packer that writes packs to r.
func (r *Repository) NewPacker() *Packer {
	return &Packer{r: r, held: map[seal.ID]bool{}, sound: map[seal.ID][]Entry{}}
}

// Avoid makes the Packer never write a pack under, or reuse, any ID in packs.
// A pack whose natural ID is avoided is written under a derived one instead.
func (p *Packer) Avoid(packs map[seal.ID]bool) {
	p.avoid = packs
}

// Reusable reports whether a run can refer to the chunk at e, an entry of the
// index, without storing it again. It is false for a pack given to Avoid.
//
// Neither the index nor a snapshot proves that the pack is still stored and
// good. So the first call for a pack reads it and opens every chunk in it, and
// each call checks that the pack's trailer has the same entry: two packs with the
// same ID can place their chunks differently. It fails with ErrCorrupt when the
// pack is missing or damaged or has no such entry. Any other error says nothing
// about the pack: the store or the keys failed, or ctx is done.
func (p *Packer) Reusable(ctx context.Context, e Entry) (bool, error) {
	if p.avoid[e.Pack] {
		return false, nil
	}
	entries, ok := p.sound[e.Pack]
	if !ok {
		pack, err := p.r.LoadPack(ctx, e.Pack)
		if err != nil {
			return false, err
		}
		if err := pack.check(ctx); err != nil {
			return false, err
		}
		entries = pack.Entries
		p.sound[e.Pack] = entries
	}
	// The entries of a trailer are in the order of their offsets.
	i, ok := slices.BinarySearchFunc(entries, e.Offset, func(t Entry, offset uint64) int {
		return cmp.Compare(t.Offset, offset)
	})
	if !ok || entries[i] != e {
		return false, newError("check index entry", p.r.layout.Name(KindPack, e.Pack), ErrCorrupt, nil)
	}
	return true, nil
}

// Has reports whether the packer already holds the chunk, written or pending.
func (p *Packer) Has(id seal.ID) bool {
	return p.held[id]
}

// Add compresses the chunk and seals it into the current pack, writing the
// pack first if the chunk would take it past the pack size. A chunk the
// packer already holds is ignored. data is not retained.
func (p *Packer) Add(ctx context.Context, id seal.ID, data []byte) error {
	if p.held[id] {
		return nil
	}
	blob, err := p.r.keys.Seal(seal.TypePack, blobAD(id), seal.CompressionZstd, data)
	if err != nil {
		return fromSeal("pack chunk", "", err)
	}
	if len(p.pending) > 0 && len(p.buf)+len(blob) > p.r.cfg.PackSize {
		if err := p.Flush(ctx); err != nil {
			return err
		}
	}
	length, err := conv.Uint32(len(blob))
	if err != nil {
		return newError("pack chunk", "", ErrCorrupt, err)
	}
	plain, err := conv.Uint32(len(data))
	if err != nil {
		return newError("pack chunk", "", ErrCorrupt, err)
	}
	p.pending = append(p.pending, Entry{
		Chunk:  id,
		Offset: uint64(len(p.buf)),
		Length: length,
		Plain:  plain,
	})
	p.buf = append(p.buf, blob...)
	p.held[id] = true
	return nil
}

// Flush writes the current pack, if it holds any chunks. It first reads the
// pack's name, and it writes only when the store answers that it holds no such
// pack. If a pack with the same ID is there, as after an interrupted run, Flush
// uses it when its trailer lists the same chunks with the same plain sizes in
// the same order and every chunk in it opens. It fails with ErrCorrupt when one
// does not, and with the context's error when it is canceled during the check.
// The places of the chunks are then the existing pack's, whose blobs can have
// other lengths. When the read fails in any other way, Flush writes nothing and
// returns the error.
//
// The read and the write are two requests. A pack that another writer stores
// between them is found only if the store's Put refuses a name that exists. A
// store that cannot refuse it atomically can replace that pack with this one,
// which holds the same chunks but can place them differently than the other
// writer's index says.
func (p *Packer) Flush(ctx context.Context) error {
	const op = "write pack"
	if len(p.pending) == 0 {
		return nil
	}
	ids := make([]byte, 0, len(p.pending)*seal.IDSize)
	for _, e := range p.pending {
		ids = append(ids, e.Chunk[:]...)
	}
	packID, err := p.r.keys.ObjectID(seal.TypePack, ids)
	if err != nil {
		return fromSeal(op, "", err)
	}
	for n := uint32(0); p.avoid[packID]; n++ {
		packID, err = p.r.keys.ObjectID(seal.TypePack, binary.BigEndian.AppendUint32(slices.Clip(ids), n))
		if err != nil {
			return fromSeal(op, "", err)
		}
	}
	for i := range p.pending {
		p.pending[i].Pack = packID
	}
	existing, err := p.r.LoadPack(ctx, packID)
	if errors.Is(err, store.ErrNotFound) {
		existing, err = p.write(ctx, packID)
	}
	if err != nil {
		return err
	}
	if existing == nil {
		p.written++
	} else {
		sameChunk := func(a, b Entry) bool { return a.Chunk == b.Chunk && a.Plain == b.Plain }
		if !slices.EqualFunc(existing.Entries, p.pending, sameChunk) {
			return newError(op, p.r.layout.Name(KindPack, packID), ErrCorrupt, nil)
		}
		// The trailer says nothing about the blobs, so each is opened before
		// the run relies on it.
		if err := existing.check(ctx); err != nil {
			return err
		}
		p.pending = existing.Entries
		p.reused++
	}
	p.entries = append(p.entries, p.pending...)
	p.pending = nil
	p.buf = nil
	return nil
}

// write stores the pending chunks as the pack with ID id. When the store
// answers that the pack exists after all, write leaves it as it is and returns
// it, with its chunks not yet checked. Otherwise the returned pack is nil.
func (p *Packer) write(ctx context.Context, id seal.ID) (*Pack, error) {
	const op = "write pack"
	plain, err := encodeTrailer(p.pending)
	if err != nil {
		return nil, newError(op, "", ErrCorrupt, err)
	}
	trailer, err := p.r.keys.Seal(seal.TypePack, trailerAD(id), seal.CompressionNone, plain)
	if err != nil {
		return nil, fromSeal(op, "", err)
	}
	trailerLen, err := conv.Uint32(len(trailer))
	if err != nil {
		return nil, newError(op, "", ErrCorrupt, err)
	}
	data := append(p.buf, trailer...)
	data = binary.BigEndian.AppendUint32(data, trailerLen)
	name := p.r.layout.Name(KindPack, id)
	err = p.r.st.Put(ctx, name, data)
	if errors.Is(err, store.ErrExists) {
		return p.r.LoadPack(ctx, id)
	}
	if err != nil {
		return nil, fromStore(op, name, err)
	}
	return nil, nil
}

// Entries returns the entries of every pack the packer has written or
// reused, in order.
func (p *Packer) Entries() []Entry {
	return slices.Clone(p.entries)
}

// Written returns how many packs the packer wrote, and how many it found
// already in the store and reused.
func (p *Packer) Written() (written, reused int) {
	return p.written, p.reused
}

// encodeTrailer returns the trailer's plaintext for entries.
func encodeTrailer(entries []Entry) ([]byte, error) {
	n, err := conv.Uint32(len(entries))
	if err != nil {
		return nil, err
	}
	b := make([]byte, 0, trailerHeader+len(entries)*trailerEntrySize)
	b = append(b, trailerVersion)
	b = binary.BigEndian.AppendUint32(b, n)
	for _, e := range entries {
		b = append(b, e.Chunk[:]...)
		b = binary.BigEndian.AppendUint64(b, e.Offset)
		b = binary.BigEndian.AppendUint32(b, e.Length)
		b = binary.BigEndian.AppendUint32(b, e.Plain)
	}
	return b, nil
}

// decodeTrailer parses a trailer's plaintext and checks that its blobs are
// contiguous from 0 to end. It reads version 1 trailers too.
func decodeTrailer(b []byte, pack seal.ID, end uint64) ([]Entry, bool) {
	if len(b) < trailerHeader {
		return nil, false
	}
	var size int
	switch b[0] {
	case trailerVersion:
		size = trailerEntrySize
	case trailerVersion1:
		size = trailerEntrySizeV1
	default:
		return nil, false
	}
	n := uint64(binary.BigEndian.Uint32(b[1:]))
	if uint64(len(b)) != trailerHeader+n*uint64(size) {
		return nil, false
	}
	entries := make([]Entry, 0, n)
	var off uint64
	for rest := b[trailerHeader:]; len(rest) > 0; rest = rest[size:] {
		e := Entry{Pack: pack}
		copy(e.Chunk[:], rest)
		e.Offset = binary.BigEndian.Uint64(rest[seal.IDSize:])
		e.Length = binary.BigEndian.Uint32(rest[seal.IDSize+8:])
		if e.Offset != off || e.Length < uint32(seal.Overhead) {
			return nil, false
		}
		if size == trailerEntrySizeV1 {
			e.Plain = e.Length - uint32(seal.Overhead)
		} else {
			e.Plain = binary.BigEndian.Uint32(rest[seal.IDSize+12:])
		}
		off += uint64(e.Length)
		entries = append(entries, e)
	}
	return entries, off == end && n > 0
}

// Pack is a pack read from the store, its trailer authenticated.
type Pack struct {
	// ID is the pack's ID.
	ID seal.ID
	// Entries lists the pack's chunks in order.
	Entries []Entry
	r       *Repository
	data    []byte
}

// LoadPack reads the pack and authenticates its trailer. A pack that is
// missing, tampered with, or stored under another pack's name fails with
// ErrCorrupt.
func (r *Repository) LoadPack(ctx context.Context, id seal.ID) (*Pack, error) {
	const op = "read pack"
	name := r.layout.Name(KindPack, id)
	data, err := r.st.Get(ctx, name)
	if err != nil {
		return nil, fromStore(op, name, err)
	}
	size := uint64(len(data)) //nolint:gosec // a length is never negative
	if size < 4 {
		return nil, newError(op, name, ErrCorrupt, nil)
	}
	tlen := uint64(binary.BigEndian.Uint32(data[size-4:]))
	if tlen > size-4 {
		return nil, newError(op, name, ErrCorrupt, nil)
	}
	end := size - 4 - tlen
	plain, err := r.keys.Open(seal.TypePack, trailerAD(id), data[end:size-4])
	if err != nil {
		return nil, fromSeal(op, name, err)
	}
	entries, ok := decodeTrailer(plain, id, end)
	if !ok {
		return nil, newError(op, name, ErrCorrupt, nil)
	}
	return &Pack{ID: id, Entries: entries, r: r, data: data[:end]}, nil
}

// Chunk opens the chunk at e, which must name this pack, and checks that its
// content has e's plain size and chunk ID. It fails with ErrCorrupt otherwise.
func (p *Pack) Chunk(e Entry) ([]byte, error) {
	const op = "read chunk"
	name := p.r.layout.Name(KindPack, p.ID)
	if e.Pack != p.ID || e.Offset > uint64(len(p.data)) || uint64(e.Length) > uint64(len(p.data))-e.Offset {
		return nil, newError(op, name, ErrCorrupt, nil)
	}
	plain, err := p.r.keys.Open(seal.TypePack, blobAD(e.Chunk), p.data[e.Offset:e.Offset+uint64(e.Length)])
	if err != nil {
		return nil, fromSeal(op, name, err)
	}
	if int64(len(plain)) != int64(e.Plain) {
		return nil, newError(op, name, ErrCorrupt, nil)
	}
	got, err := p.r.ChunkID(plain)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(got[:], e.Chunk[:]) {
		return nil, newError(op, name, ErrCorrupt, nil)
	}
	return plain, nil
}

// check opens every chunk of the pack. It stops at the first that does not open,
// and when ctx is done.
func (p *Pack) check(ctx context.Context) error {
	for _, e := range p.Entries {
		if _, err := p.Chunk(e); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return fromStore("check pack", p.r.layout.Name(KindPack, p.ID), err)
		}
	}
	return nil
}

// ReadChunk loads e's pack and returns the chunk.
func (r *Repository) ReadChunk(ctx context.Context, e Entry) ([]byte, error) {
	p, err := r.LoadPack(ctx, e.Pack)
	if err != nil {
		return nil, err
	}
	return p.Chunk(e)
}
