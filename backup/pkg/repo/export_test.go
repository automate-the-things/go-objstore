package repo

import (
	"context"
	"encoding/binary"
	"slices"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
)

// NewTestRepo is newRepo for the external test package.
var NewTestRepo = newRepo

// WriteVersion1 stores the chunks as an agent without compression did: one
// version 1 pack of uncompressed blobs and one version 1 index. It returns
// the chunk IDs in order.
func (r *Repository) WriteVersion1(ctx context.Context, chunks ...[]byte) ([]seal.ID, error) {
	var ids []seal.ID
	var idBytes, body, trailerEntries []byte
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
		e := Entry{Chunk: id, Offset: uint64(len(body)), Length: uint32(len(blob))}
		trailerEntries = append(trailerEntries, id[:]...)
		trailerEntries = appendLocation(trailerEntries, e)
		body = append(body, blob...)
		ids, idBytes, entries = append(ids, id), append(idBytes, id[:]...), append(entries, e)
	}
	header := binary.BigEndian.AppendUint32([]byte{1}, uint32(len(entries)))

	packID, err := r.keys.ObjectID(seal.TypePack, idBytes)
	if err != nil {
		return nil, err
	}
	trailer, err := r.keys.Seal(seal.TypePack, trailerAD(packID), seal.CompressionNone,
		slices.Concat(header, trailerEntries))
	if err != nil {
		return nil, err
	}
	pack := slices.Concat(body, trailer, binary.BigEndian.AppendUint32(nil, uint32(len(trailer))))
	if err := r.st.Put(ctx, r.layout.Name(KindPack, packID), pack); err != nil {
		return nil, err
	}

	slices.SortFunc(entries, func(a, b Entry) int { return slices.Compare(a.Chunk[:], b.Chunk[:]) })
	index := slices.Clone(header)
	for _, e := range entries {
		index = append(index, e.Chunk[:]...)
		index = append(index, packID[:]...)
		index = appendLocation(index, e)
	}
	_, err = r.putSealed(ctx, "test", KindIndex, index)
	return ids, err
}

// appendLocation appends the offset and length of a version 1 entry.
func appendLocation(b []byte, e Entry) []byte {
	b = binary.BigEndian.AppendUint64(b, e.Offset)
	return binary.BigEndian.AppendUint32(b, e.Length)
}
