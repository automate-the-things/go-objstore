package seal

import (
	"errors"
	"math"

	"github.com/klauspost/compress/zstd"
)

// MaxDecompressed is the largest plaintext, in bytes, that is compressed or
// that a compressed payload may decompress to. It is the largest chunk a
// repository can have (chunker.MaxMax).
const MaxDecompressed = 256 << 20

// maxWindow is the largest window a frame may state (RFC 8878, section
// 3.1.1.1.2), or the largest an int holds. The window needs no memory of its
// own here, because a frame is decoded into the buffer that is returned.
const maxWindow = min(1<<41+7<<38, math.MaxInt)

// A zstd block is at least minBlock bytes and holds at most maxBlock bytes of
// plaintext.
const (
	minBlock = 4
	maxBlock = 128 << 10
)

var errNotFrame = errors.New("payload does not start with a zstd data frame")

// codec is the encoder and the decoder of one Keys. Their buffers keep
// plaintext between calls, so they live no longer than the keys do. Both are
// safe for concurrent use until close.
type codec struct {
	enc *zstd.Encoder
	dec *decoder
}

// newCodec returns a codec for plaintexts of up to MaxDecompressed bytes.
func newCodec() (*codec, error) {
	// Without zero frames an empty plaintext would become no frame at all.
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithZeroFrames(true))
	if err != nil {
		return nil, err
	}
	dec, err := newDecoder(MaxDecompressed)
	if err != nil {
		return nil, err
	}
	return &codec{enc: enc, dec: dec}, nil
}

// close drops the encoder and the decoder with their buffers. The codec cannot
// be used after it.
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
// writes only into the capacity of the buffer it is given, and decodeZstd keeps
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
		return encodeZstd(op, c.enc, MaxDecompressed, plaintext)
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
// plaintext, but any other run of frames that starts with a data frame is
// decoded too, with or without content sizes.
//
// The room for the output starts at the first frame's content size, or at the
// payload's length when the frame has none, and doubles until the output fits.
// It never passes what the payload's blocks can hold, so a small payload does
// not claim the whole limit. decodeZstd returns no bytes with an error: the
// decoder's partial output is dropped.
func decodeZstd(op string, dec *decoder, payload []byte) ([]byte, error) {
	var h zstd.Header
	if err := h.Decode(payload); err != nil {
		return nil, newError(op, ErrMalformed, err)
	}
	if h.Skippable {
		return nil, newError(op, ErrMalformed, errNotFrame)
	}
	if h.HasFCS && h.FrameContentSize > dec.limit {
		return nil, newError(op, ErrTooLarge, nil)
	}
	length := uint64(len(payload))
	most := min(dec.limit, (length/minBlock+1)*maxBlock)
	room := length
	if h.HasFCS {
		room = h.FrameContentSize
	}
	for {
		room = min(room, most)
		plaintext, err := dec.DecodeAll(payload, make([]byte, 0, room))
		switch {
		case err == nil:
			return plaintext, nil
		case !errors.Is(err, zstd.ErrDecoderSizeExceeded):
			return nil, newError(op, ErrMalformed, err)
		case room == dec.limit:
			return nil, newError(op, ErrTooLarge, err)
		case room == most:
			// A frame states more than its blocks can hold.
			return nil, newError(op, ErrMalformed, err)
		}
		room = 2*room + length
	}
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
