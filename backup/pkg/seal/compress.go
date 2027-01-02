package seal

import (
	"errors"
	"math"

	"github.com/klauspost/compress/zstd"

	"github.com/jeremyhahn/go-objstore/backup/pkg/chunker"
)

// maxWindow is the largest window a frame may state (RFC 8878, section
// 3.1.1.1.2), or the largest an int holds. The window needs no memory of its
// own here, because a frame is decoded into the buffer that is returned.
const maxWindow = min(1<<41+7<<38, math.MaxInt)

// The parts of a frame that frameLen passes over (RFC 8878, section 3.1.1): the
// length of a block header, the type of a block that repeats one byte, and the
// length of the checksum at the end.
const (
	blockHeader = 3
	blockRLE    = 1
	checksumLen = 4
)

// The first room for a frame's content is at most believedSize bytes, or
// believedRatio times the frame's length, and never more than firstRoom bytes.
// The largest chunk of the default sizes fits into firstRoom.
const (
	believedSize  = 1 << 20
	believedRatio = 16
	firstRoom     = 8 << 20
)

var (
	errCutFrame = errors.New("payload ends inside a zstd frame")
	errNoFrame  = errors.New("payload holds no zstd data frame")
)

// codec is the encoder and the decoder of one Keys. Their buffers keep
// plaintext between calls, so they live no longer than the keys do. Both are
// safe for concurrent use until close.
//
// That does not cover all plaintext: the library decodes some Huffman-coded
// literals through a buffer of 1 KiB from a sync.Pool, and offers no way to
// avoid it. The Go runtime keeps such a buffer until its second garbage
// collection after the last use, whatever becomes of the decoder.
type codec struct {
	enc *zstd.Encoder
	dec *decoder
}

// newCodec returns a codec for plaintexts of up to chunker.MaxMax bytes, the
// largest chunk a repository can have.
func newCodec() (*codec, error) {
	// Without zero frames an empty plaintext would become no frame at all.
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithZeroFrames(true))
	if err != nil {
		return nil, err
	}
	dec, err := newDecoder(chunker.MaxMax)
	if err != nil {
		return nil, err
	}
	return &codec{enc: enc, dec: dec}, nil
}

// close drops the encoder and the decoder with their own buffers, which are
// freed and not overwritten. The codec cannot be used after it.
func (c *codec) close() {
	c.dec.Close()
	c.enc, c.dec = nil, nil
}

// decoder is a zstd decoder and the most bytes a payload may decompress to.
type decoder struct {
	*zstd.Decoder
	limit uint64
}

// newDecoder returns a decoder that refuses to decompress past limit bytes. It
// writes only into the capacity of the buffer it is given, and appendFrame keeps
// that capacity within limit. The library's own memory limit is no bound for
// this: it starts again with each frame, and it refuses a frame that states a
// larger window however little the frame holds.
func newDecoder(limit uint64) (*decoder, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(maxWindow), zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, err
	}
	return &decoder{Decoder: dec, limit: limit}, nil
}

// compress returns plaintext compressed with alg.
func (c *codec) compress(op string, alg Compression, plaintext []byte) ([]byte, error) {
	switch alg {
	case CompressionNone:
		return plaintext, nil
	case CompressionZstd:
		return encodeZstd(op, c.enc, chunker.MaxMax, plaintext)
	default:
		return nil, unsupported(op, alg)
	}
}

// decompress returns payload decompressed with alg.
func (c *codec) decompress(op string, alg Compression, payload []byte) ([]byte, error) {
	switch alg {
	case CompressionNone:
		return payload, nil
	case CompressionZstd:
		return decodeZstd(op, c.dec, payload)
	default:
		return nil, unsupported(op, alg)
	}
}

// encodeZstd compresses plaintext with enc. A plaintext longer than limit is
// refused, because it could not be read back.
func encodeZstd(op string, enc *zstd.Encoder, limit int, plaintext []byte) ([]byte, error) {
	if len(plaintext) > limit {
		return nil, newError(op, ErrTooLarge, nil)
	}
	return enc.EncodeAll(plaintext, nil), nil
}

// decodeZstd decompresses payload with dec, whose limit bounds the output of
// all the payload's frames together. The writer makes one frame of each
// plaintext, but any other run of frames that holds a data frame is decoded too,
// with or without content sizes. Skippable frames are passed over.
//
// It returns no bytes with an error: the decoder's partial output is dropped.
func decodeZstd(op string, dec *decoder, payload []byte) ([]byte, error) {
	plaintext, found := []byte{}, false
	for len(payload) > 0 {
		var h zstd.Header
		if err := h.Decode(payload); err != nil {
			return nil, newError(op, ErrMalformed, err)
		}
		size, err := frameLen(payload, &h)
		if err != nil {
			return nil, newError(op, ErrMalformed, err)
		}
		if !h.Skippable {
			found = true
			plaintext, err = dec.appendFrame(plaintext, payload[:size], &h)
			switch {
			case errors.Is(err, zstd.ErrDecoderSizeExceeded):
				return nil, newError(op, ErrTooLarge, err)
			case err != nil:
				return nil, newError(op, ErrMalformed, err)
			}
		}
		payload = payload[size:]
	}
	if !found {
		return nil, newError(op, ErrMalformed, errNoFrame)
	}
	return plaintext, nil
}

// frameLen returns the length of the frame that payload starts with and whose
// header is h. It reads the block headers and not the blocks. The sum is an int64
// and is compared with the payload's length before each block, so that no stated
// size can overflow it, also where an int has 32 bits.
func frameLen(payload []byte, h *zstd.Header) (int64, error) {
	left := int64(len(payload))
	size := int64(h.HeaderSize)
	if h.Skippable {
		size += int64(h.SkippableSize)
	}
	for last := h.Skippable; !last; {
		if size > left-blockHeader {
			return 0, errCutFrame
		}
		b := payload[size:]
		v := int64(b[0]) | int64(b[1])<<8 | int64(b[2])<<16
		last = v&1 != 0
		size += blockHeader
		if v>>1&3 == blockRLE {
			size++
		} else {
			size += v >> 3
		}
	}
	if h.HasCheckSum {
		size += checksumLen
	}
	if size > left {
		return 0, errCutFrame
	}
	return size, nil
}

// appendFrame decompresses frame, one data frame with the header h, and appends
// its content to out. The error is zstd.ErrDecoderSizeExceeded when out would
// pass the limit.
//
// The room for the content starts at the content size that the header states, or
// at the frame's length when it states none. A size above firstRoom, or far above
// the frame's length, is not believed at first: a false one, or a frame damaged at
// its start, would claim up to the limit before a byte is decoded. A frame that
// states such a size is then decoded without it, and the room
// doubles each time the content has filled it, until the stated size fits. So
// the memory used follows the content that is there. The last pass always
// decodes the frame as it is, which checks the stated size.
func (d *decoder) appendFrame(out, frame []byte, h *zstd.Header) ([]byte, error) {
	used := uint64(len(out))
	if h.HasFCS && h.FrameContentSize > d.limit-used {
		return nil, zstd.ErrDecoderSizeExceeded
	}
	claim := uint64(len(frame))
	if h.HasFCS {
		claim = min(h.FrameContentSize, max(believedSize, believedRatio*claim))
	}
	claim = min(claim, firstRoom)
	room := uint64(cap(out))
	if room-used < claim {
		room = min(max(used+claim, 2*room), d.limit)
	}
	var unsized []byte
	for {
		if room > uint64(cap(out)) {
			out = append(make([]byte, 0, room), out...)
		}
		fits := !h.HasFCS || h.FrameContentSize <= room-used
		input := frame
		if !fits {
			if unsized == nil {
				var err error
				if unsized, err = d.withoutSize(frame, h); err != nil {
					return nil, err
				}
			}
			input = unsized
		}
		got, err := d.DecodeAll(input, out)
		switch {
		case err == nil && !fits:
			// The content ended below the stated size.
			return nil, zstd.ErrFrameSizeMismatch
		case !errors.Is(err, zstd.ErrDecoderSizeExceeded):
			return got, err
		case h.HasFCS && fits:
			// The content goes on past the stated size.
			return nil, zstd.ErrFrameSizeExceeded
		case room == d.limit:
			return nil, err
		}
		room = min(2*room+claim, d.limit)
		if h.HasFCS {
			room = min(room, used+h.FrameContentSize)
		}
	}
}

// withoutSize returns a copy of frame, whose header is h, that states no content
// size. Its window is the limit, which no content within the limit can pass.
func (d *decoder) withoutSize(frame []byte, h *zstd.Header) ([]byte, error) {
	plain := zstd.Header{WindowSize: d.limit, DictionaryID: h.DictionaryID, HasCheckSum: h.HasCheckSum}
	out, err := plain.AppendTo(make([]byte, 0, len(frame)))
	if err != nil {
		return nil, err
	}
	return append(out, frame[h.HeaderSize:]...), nil
}

// algorithmError is the cause of ErrUnsupportedCompression. It names the
// algorithm that was refused.
type algorithmError struct {
	algorithm Compression
}

// Error returns the algorithm's name.
func (e algorithmError) Error() string {
	return e.algorithm.String()
}

// unsupported reports the algorithm c by name.
func unsupported(op string, c Compression) error {
	return newError(op, ErrUnsupportedCompression, algorithmError{algorithm: c})
}
