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

// The process has one encoder and one decoder. EncodeAll and DecodeAll are safe
// for concurrent use.
var (
	zstdEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
		// Without zero frames an empty plaintext would become no frame at all.
		return zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithZeroFrames(true))
	})
	zstdDecoder = sync.OnceValues(func() (*zstd.Decoder, error) {
		return newDecoder(MaxDecompressed)
	})
)

// newDecoder returns a decoder that refuses to decompress past limit bytes.
func newDecoder(limit uint64) (*zstd.Decoder, error) {
	return zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(limit))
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

// decodeZstd decompresses payload with dec, whose limit bounds the output. It
// returns no bytes with an error: the decoder's partial output is dropped.
func decodeZstd(op string, dec *zstd.Decoder, payload []byte) ([]byte, error) {
	plaintext, err := dec.DecodeAll(payload, nil)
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
