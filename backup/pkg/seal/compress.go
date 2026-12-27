package seal

import (
	"errors"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// MaxDecompressed is the largest plaintext, in bytes, that is compressed or
// that a compressed payload may decompress to. It is the largest chunk a
// repository can have (chunker.MaxMax).
const MaxDecompressed = 256 << 20

// maxUnsized is the largest plaintext whose frame does not record its content
// size: the encoder leaves the size out of the header below 256 bytes.
const maxUnsized = 255

var errNotFrame = errors.New("payload does not start with a zstd data frame")

// The process has one encoder and one decoder. EncodeAll and DecodeAll are safe
// for concurrent use.
var (
	zstdEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
		// Without zero frames an empty plaintext would become no frame at all.
		return zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithZeroFrames(true))
	})
	zstdDecoder = sync.OnceValues(func() (*decoder, error) {
		return newDecoder(MaxDecompressed)
	})
)

// decoder is a zstd decoder and the most bytes a payload may decompress to.
type decoder struct {
	*zstd.Decoder
	limit uint64
}

// newDecoder returns a decoder that refuses to decompress past limit bytes. It
// writes only into the capacity of the buffer it is given, because the
// library's own memory limit starts again with each frame of a payload.
func newDecoder(limit uint64) (*decoder, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(limit), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, err
	}
	return &decoder{Decoder: dec, limit: limit}, nil
}

// compress returns plaintext compressed with c.
func compress(op string, c Compression, plaintext []byte) ([]byte, error) {
	switch c {
	case CompressionNone:
		return plaintext, nil
	case CompressionZstd:
		enc, err := zstdEncoder()
		if err != nil {
			return nil, newError(op, ErrUnsupportedCompression, err)
		}
		return encodeZstd(op, enc, MaxDecompressed, plaintext)
	default:
		return nil, unsupported(op, c)
	}
}

// decompress returns payload decompressed with c.
func decompress(op string, c Compression, payload []byte) ([]byte, error) {
	switch c {
	case CompressionNone:
		return payload, nil
	case CompressionZstd:
		dec, err := zstdDecoder()
		if err != nil {
			return nil, newError(op, ErrUnsupportedCompression, err)
		}
		return decodeZstd(op, dec, payload)
	default:
		return nil, unsupported(op, c)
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

// decodeZstd decompresses payload with dec, whose limit bounds the output. The
// writer makes one frame of each plaintext, an empty one too, so the first
// frame's header gives the room for the whole payload: more output than that,
// from this frame or from others after it, is refused. It returns no bytes with
// an error: the decoder's partial output is dropped.
func decodeZstd(op string, dec *decoder, payload []byte) ([]byte, error) {
	var h zstd.Header
	if err := h.Decode(payload); err != nil {
		return nil, newError(op, ErrMalformed, err)
	}
	if h.Skippable {
		return nil, newError(op, ErrMalformed, errNotFrame)
	}
	size := uint64(maxUnsized)
	if h.HasFCS {
		size = h.FrameContentSize
	}
	if size > dec.limit {
		return nil, newError(op, ErrTooLarge, nil)
	}
	plaintext, err := dec.DecodeAll(payload, make([]byte, 0, size))
	switch {
	case err == nil:
		return plaintext, nil
	case errors.Is(err, zstd.ErrDecoderSizeExceeded), errors.Is(err, zstd.ErrWindowSizeExceeded):
		return nil, newError(op, ErrTooLarge, err)
	default:
		return nil, newError(op, ErrMalformed, err)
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
