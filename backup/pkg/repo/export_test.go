package repo

import (
	"context"
	"encoding/binary"
	"slices"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// NewTestRepo is newRepo for the external test package.
var NewTestRepo = newRepo

// Passphrase is passphrase for the external test package.
var Passphrase = passphrase

// WriteVersion1Pack stores the chunks as an agent without compression did, in
// one version 1 pack of uncompressed blobs, and writes no index, as a run that
// stopped early. It returns the pack's entries in order.
func (r *Repository) WriteVersion1Pack(ctx context.Context, chunks ...[]byte) ([]Entry, error) {
	var idBytes, body []byte
	var entries []Entry
	for _, c := range chunks {
		id, err := r.ChunkID(c)
		if err != nil {
			return nil, err
		}
		blob, err := r.keys.Seal(seal.TypePack, blobAD(id), seal.CompressionNone, c)
		if err != nil {
			return nil, err
		}
		entries = append(entries, Entry{
			Chunk: id, Offset: uint64(len(body)), Length: uint32(len(blob)), Plain: uint32(len(c)),
		})
		body = append(body, blob...)
		idBytes = append(idBytes, id[:]...)
	}
	packID, err := r.keys.ObjectID(seal.TypePack, idBytes)
	if err != nil {
		return nil, err
	}
	plain := version1Header(entries)
	for i := range entries {
		entries[i].Pack = packID
		plain = append(plain, entries[i].Chunk[:]...)
		plain = appendLocation(plain, entries[i])
	}
	trailer, err := r.keys.Seal(seal.TypePack, trailerAD(packID), seal.CompressionNone, plain)
	if err != nil {
		return nil, err
	}
	pack := slices.Concat(body, trailer, binary.BigEndian.AppendUint32(nil, uint32(len(trailer))))
	return entries, r.st.Put(ctx, r.layout.Name(KindPack, packID), pack)
}

// WriteVersion1 stores the chunks as WriteVersion1Pack does, with a version 1
// index of the pack. It returns the chunk IDs in order.
func (r *Repository) WriteVersion1(ctx context.Context, chunks ...[]byte) ([]seal.ID, error) {
	entries, err := r.WriteVersion1Pack(ctx, chunks...)
	if err != nil {
		return nil, err
	}
	ids := make([]seal.ID, len(entries))
	for i, e := range entries {
		ids[i] = e.Chunk
	}
	slices.SortFunc(entries, func(a, b Entry) int { return slices.Compare(a.Chunk[:], b.Chunk[:]) })
	index := version1Header(entries)
	for _, e := range entries {
		index = append(index, e.Chunk[:]...)
		index = append(index, e.Pack[:]...)
		index = appendLocation(index, e)
	}
	_, err = r.putSealed(ctx, "test", KindIndex, index)
	return ids, err
}

// WrongTrailer returns the pack at entries, all that it holds, with a trailer
// that adds one to the plain size of its first chunk. The blobs do not change.
func (r *Repository) WrongTrailer(ctx context.Context, entries []Entry) (name string, pack []byte, err error) {
	id := entries[0].Pack
	name = r.layout.Name(KindPack, id)
	data, err := r.st.Get(ctx, name)
	if err != nil {
		return "", nil, err
	}
	wrong := slices.Clone(entries)
	wrong[0].Plain++
	plain, err := encodeTrailer(wrong)
	if err != nil {
		return "", nil, err
	}
	trailer, err := r.keys.Seal(seal.TypePack, trailerAD(id), seal.CompressionNone, plain)
	if err != nil {
		return "", nil, err
	}
	last := entries[len(entries)-1]
	blobs := data[:last.Offset+uint64(last.Length)]
	return name, slices.Concat(blobs, trailer, binary.BigEndian.AppendUint32(nil, uint32(len(trailer)))), nil
}

// version1Header returns the version and count that start a version 1 trailer
// or index of entries.
func version1Header(entries []Entry) []byte {
	return binary.BigEndian.AppendUint32([]byte{1}, uint32(len(entries)))
}

// appendLocation appends the offset and length of a version 1 entry.
func appendLocation(b []byte, e Entry) []byte {
	b = binary.BigEndian.AppendUint64(b, e.Offset)
	return binary.BigEndian.AppendUint32(b, e.Length)
}
