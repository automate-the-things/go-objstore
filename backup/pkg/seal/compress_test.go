package seal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// testLimit is the decoder limit of the size bound tests.
const testLimit = 1 << 20

// smallSize is the largest plaintext whose frame this package's writer makes
// without a content size.
const smallSize = 255

func testDecoder(t testing.TB) *decoder {
	t.Helper()
	dec, err := newDecoder(testLimit)
	if err != nil {
		t.Fatalf("newDecoder: %v", err)
	}
	t.Cleanup(dec.Close)
	return dec
}

// frame returns plain as one zstd frame that records its content size.
func testCodec(t testing.TB) *codec {
	t.Helper()
	c, err := newCodec()
	if err != nil {
		t.Fatalf("newCodec: %v", err)
	}
	t.Cleanup(c.close)
	return c
}

func frame(t testing.TB, plain []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithZeroFrames(true))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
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
	// Without a flush a short frame would record its size.
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	var h zstd.Header
	if err := h.Decode(buf.Bytes()); err != nil || h.HasFCS {
		t.Fatalf("header %+v, %v; want no content size", h, err)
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
	_, openErr := testCodec(t).decompress("open", Compression(7), nil)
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
	unsized := streamedFrame(t, zeros[:smallSize])
	for name, payload := range map[string][]byte{
		"content size":                        frame(t, zeros),
		"no content size":                     streamedFrame(t, zeros),
		"two frames":                          append(bytes.Clone(part), part...),
		"frames without a content size":       bytes.Repeat(streamedFrame(t, zeros[:768<<10]), 3),
		"small frames":                        bytes.Repeat(frame(t, zeros[:1<<10]), testLimit>>10+1),
		"small frames without a content size": bytes.Repeat(unsized, testLimit/smallSize+1),
		"large frame after a small one":       append(frame(t, zeros[:1]), frame(t, zeros[:testLimit])...),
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
		for want, payload := range map[int][]byte{testLimit: frame(t, zeros[:testLimit]), smallSize: unsized} {
			got, err := decodeZstd("open", dec, payload)
			if err != nil || len(got) != want {
				t.Fatalf("got %d bytes, error %v; want %d bytes", len(got), err, want)
			}
		}
	})

	t.Run("plaintext", func(t *testing.T) {
		enc := testCodec(t).enc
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

// TestDecompressAnyFrames opens valid payloads that this package does not write
// but RFC 8878 allows.
func TestDecompressAnyFrames(t *testing.T) {
	dec := testDecoder(t)
	text := repeatedText(testLimit)
	small := streamedFrame(t, text[:smallSize])
	skippable := []byte{0x50, 0x2a, 0x4d, 0x18, 1, 0, 0, 0, 0}
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	// One frame that states the largest window there is and holds one raw byte.
	widest := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0xff, 9, 0, 0, text[0]}
	for name, tc := range map[string]struct{ payload, want []byte }{
		"no content size":            {streamedFrame(t, text[:1<<10]), text[:1<<10]},
		"no content size, at limit":  {streamedFrame(t, text), text},
		"two frames":                 {join(frame(t, text[:300]), frame(t, text[300:90000])), text[:90000]},
		"two frames, at limit":       {join(frame(t, text[:1000]), frame(t, text[1000:])), text},
		"two frames without a size":  {join(small, streamedFrame(t, text[smallSize:5000])), text[:5000]},
		"after an empty frame":       {join(frame(t, nil), small), text[:smallSize]},
		"many small frames":          {bytes.Repeat(small, 1000), bytes.Repeat(text[:smallSize], 1000)},
		"before a skippable frame":   {join(frame(t, text[:700]), skippable), text[:700]},
		"around a skippable frame":   {join(frame(t, text[:700]), skippable, frame(t, text[700:2000])), text[:2000]},
		"the largest window allowed": {widest, text[:1]},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := decodeZstd("open", dec, tc.payload)
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Fatalf("got %d bytes, error %v; want the %d bytes written", len(got), err, len(tc.want))
			}
		})
	}
}

// TestDecompressMixedFrames opens runs of frames of many sizes, so that the room
// for the output runs out at many places in a frame and a block.
func TestDecompressMixedFrames(t *testing.T) {
	dec := testDecoder(t)
	rng := rand.New(rand.NewPCG(3, 4))
	for i := range 60 {
		var payload, want []byte
		for range 1 + rng.IntN(5) {
			plain := repeatedText(rng.IntN(testLimit / 5))
			for j := 0; j < len(plain); j += 1 + rng.IntN(1+3*i) {
				plain[j] = byte(rng.Uint32())
			}
			if rng.IntN(2) == 0 {
				payload = append(payload, frame(t, plain)...)
			} else {
				payload = append(payload, streamedFrame(t, plain)...)
			}
			want = append(want, plain...)
		}
		got, err := decodeZstd("open", dec, payload)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("run %d: got %d bytes, error %v; want %d", i, len(got), err, len(want))
		}
	}
}

// TestDecompressMemory checks that a small payload costs far less memory than
// the limit, and than the size its header states.
func TestDecompressMemory(t *testing.T) {
	const most = 8 << 20
	dec, err := newDecoder(MaxDecompressed)
	if err != nil {
		t.Fatalf("newDecoder: %v", err)
	}
	defer dec.Close()
	text := repeatedText(64 << 10)
	// A header that states 200 MiB before one raw block of one byte.
	liar := append(binary.LittleEndian.AppendUint32([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xa0}, 200<<20), 9, 0, 0, 'x')
	for name, tc := range map[string]struct {
		payload []byte
		want    int
		err     error
	}{
		"no content size":                 {streamedFrame(t, text), len(text), nil},
		"false content size":              {liar, 0, ErrMalformed},
		"false content size, second":      {append(frame(t, text), liar...), 0, ErrMalformed},
		"small frames, no size":           {bytes.Repeat(streamedFrame(t, text[:100]), 100), 100 * 100, nil},
		"small frames after an empty one": {append(frame(t, nil), frame(t, text)...), len(text), nil},
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			got, err := decodeZstd("open", dec, tc.payload)
			runtime.ReadMemStats(&after)
			if !errors.Is(err, tc.err) || len(got) != tc.want {
				t.Fatalf("got %d bytes, error %v; want %d bytes, error %v", len(got), err, tc.want, tc.err)
			}
			if used := after.TotalAlloc - before.TotalAlloc; used > most {
				t.Fatalf("%d bytes allocated for a payload of %d, want at most %d", used, len(tc.payload), most)
			}
		})
	}
}

// TestZstdWriterSizes opens what the writer makes at the sizes where its frame
// header changes form.
func TestZstdWriterSizes(t *testing.T) {
	c := testCodec(t)
	for _, n := range []int{0, 1, 255, 256, 1024, 1025, 64<<10 + 256, 9 << 20} {
		plain := repeatedText(n)
		payload, err := c.compress("seal", CompressionZstd, plain)
		if err != nil {
			t.Fatalf("compress %d bytes: %v", n, err)
		}
		got, err := c.decompress("open", CompressionZstd, payload)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("decompress %d bytes: got %d, %v", n, len(got), err)
		}
	}
}

func TestZstdDamagedPayload(t *testing.T) {
	whole := frame(t, repeatedText(4<<10))
	random := make([]byte, 4<<10)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range random {
		random[i] = byte(rng.Uint32())
	}
	skippable := []byte{0x50, 0x2a, 0x4d, 0x18, 1, 0, 0, 0, 0}
	damaged := [][]byte{random, skippable}
	for n := 0; n < len(whole); n++ {
		damaged = append(damaged, whole[:n])
	}
	c := testCodec(t)
	for _, payload := range damaged {
		got, err := c.decompress("open", CompressionZstd, payload)
		assertTyped(t, err, ErrMalformed)
		if got != nil {
			t.Fatalf("%d bytes returned with the error", len(got))
		}
	}
}
