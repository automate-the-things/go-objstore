package seal

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// testLimit is the decoder limit of the size bound tests.
const testLimit = 1 << 20

func testDecoder(t testing.TB) *zstd.Decoder {
	t.Helper()
	dec, err := newDecoder(testLimit)
	if err != nil {
		t.Fatalf("newDecoder: %v", err)
	}
	t.Cleanup(dec.Close)
	return dec
}

// frame returns plain as one zstd frame that records its content size.
func frame(t testing.TB, plain []byte) []byte {
	t.Helper()
	enc, err := zstdEncoder()
	if err != nil {
		t.Fatalf("zstdEncoder: %v", err)
	}
	return enc.EncodeAll(plain, nil)
}

// streamedFrame returns plain as one zstd frame without a content size.
func streamedFrame(t testing.TB, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf, zstd.WithWindowSize(64<<10))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return buf.Bytes()
}

// repeatedText returns n bytes of a repeated sentence.
func repeatedText(n int) []byte {
	const text = "the quick brown fox jumps over the lazy dog\n"
	return bytes.Repeat([]byte(text), n/len(text)+1)[:n]
}

func TestZstdRoundTrip(t *testing.T) {
	k := newKeys(t, 1)
	id := []byte("object-id")
	for name, plain := range map[string][]byte{
		"text": repeatedText(64 << 10), "one byte": []byte("x"), "empty": nil,
	} {
		t.Run(name, func(t *testing.T) {
			sealed, err := k.Seal(TypePack, id, CompressionZstd, plain)
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			if sealed[offCompress] != 1 {
				t.Fatalf("compression byte = %d, want 1", sealed[offCompress])
			}
			if len(plain) == 64<<10 && len(sealed) >= len(plain) {
				t.Fatalf("sealed %d bytes into %d: not compressed", len(plain), len(sealed))
			}
			got, err := k.Open(TypePack, id, sealed)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("Open returned %d bytes that differ from the %d sealed", len(got), len(plain))
			}
		})
	}
}

func TestCompressionByteIsAuthenticated(t *testing.T) {
	k := newKeys(t, 1)
	id := []byte("object-id")
	for _, tc := range []struct{ from, to Compression }{
		{CompressionZstd, CompressionNone},
		{CompressionNone, CompressionZstd},
	} {
		sealed, err := k.Seal(TypePack, id, tc.from, repeatedText(1<<10))
		if err != nil {
			t.Fatalf("Seal(%v): %v", tc.from, err)
		}
		if sealed[offCompress] != byte(tc.from) {
			t.Fatalf("compression byte = %d, want %d", sealed[offCompress], tc.from)
		}
		sealed[offCompress] = byte(tc.to)
		got, err := k.Open(TypePack, id, sealed)
		assertTyped(t, err, ErrOpen)
		if got != nil {
			t.Fatalf("Open returned %d bytes with its error", len(got))
		}
	}
}

func TestUnknownCompressionIsNamed(t *testing.T) {
	const want = "compression(7)"
	_, sealErr := newKeys(t, 1).Seal(TypePack, nil, Compression(7), nil)
	_, openErr := decompress("open", Compression(7), nil)
	for _, err := range []error{sealErr, openErr} {
		assertTyped(t, err, ErrUnsupportedCompression)
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
}

func TestDecompressBound(t *testing.T) {
	dec := testDecoder(t)
	zeros := make([]byte, 2*testLimit)
	part := frame(t, zeros[:768<<10])
	for name, payload := range map[string][]byte{
		"content size":    frame(t, zeros),
		"no content size": streamedFrame(t, zeros),
		"two frames":      append(bytes.Clone(part), part...),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := decodeZstd("open", dec, payload)
			assertTyped(t, err, ErrTooLarge)
			if got != nil {
				t.Fatalf("%d bytes returned with the error", len(got))
			}
		})
	}

	t.Run("at the limit", func(t *testing.T) {
		for _, payload := range [][]byte{frame(t, zeros[:testLimit]), streamedFrame(t, zeros[:testLimit])} {
			got, err := decodeZstd("open", dec, payload)
			if err != nil || len(got) != testLimit {
				t.Fatalf("got %d bytes, error %v; want %d bytes", len(got), err, testLimit)
			}
		}
	})

	t.Run("plaintext", func(t *testing.T) {
		enc, err := zstdEncoder()
		if err != nil {
			t.Fatalf("zstdEncoder: %v", err)
		}
		if _, err := encodeZstd("seal", enc, testLimit, zeros[:testLimit]); err != nil {
			t.Fatalf("a plaintext at the limit: %v", err)
		}
		got, err := encodeZstd("seal", enc, testLimit, zeros[:testLimit+1])
		assertTyped(t, err, ErrTooLarge)
		if got != nil {
			t.Fatalf("%d bytes returned with the error", len(got))
		}
	})
}

func TestZstdDamagedPayload(t *testing.T) {
	whole := frame(t, repeatedText(4<<10))
	random := make([]byte, 4<<10)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range random {
		random[i] = byte(rng.Uint32())
	}
	damaged := [][]byte{random}
	for n := 1; n < len(whole); n++ {
		damaged = append(damaged, whole[:n])
	}
	for _, payload := range damaged {
		got, err := decompress("open", CompressionZstd, payload)
		assertTyped(t, err, ErrMalformed)
		if got != nil {
			t.Fatalf("%d bytes returned with the error", len(got))
		}
	}
}
