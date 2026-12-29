package seal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/huff0"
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

func testCodec(t testing.TB) *codec {
	t.Helper()
	c, err := newCodec()
	if err != nil {
		t.Fatalf("newCodec: %v", err)
	}
	t.Cleanup(c.close)
	return c
}

// frame returns plain as one zstd frame that records its content size.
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

// widestDescriptor returns the window descriptor (RFC 8878, section 3.1.1.1.2)
// of the largest window that an int can hold on the target.
func widestDescriptor() byte {
	for d := 0xff; ; d-- {
		base := uint64(1) << (10 + d>>3)
		if base+base/8*uint64(d&7) <= math.MaxInt {
			return byte(d)
		}
	}
}

// TestDecompressAnyFrames opens valid payloads that this package does not write
// but RFC 8878 allows.
func TestDecompressAnyFrames(t *testing.T) {
	dec := testDecoder(t)
	text := repeatedText(testLimit)
	small := streamedFrame(t, text[:smallSize])
	skippable := []byte{0x50, 0x2a, 0x4d, 0x18, 1, 0, 0, 0, 0}
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	// One frame that states the largest window an int can hold here, and holds
	// one raw byte.
	widest := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, widestDescriptor(), 9, 0, 0, text[0]}
	unnumbered := []byte{0x5f, 0x2a, 0x4d, 0x18, 0, 0, 0, 0}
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
		"after a skippable frame":    {join(skippable, frame(t, text[:700])), text[:700]},
		"after an empty skippable":   {join(unnumbered, frame(t, text[:700])), text[:700]},
		"after skippable frames":     {join(skippable, unnumbered, skippable, small), text[:smallSize]},
		"skippable, at limit":        {join(skippable, streamedFrame(t, text)), text},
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
	dec := testCodec(t).dec
	text := repeatedText(64 << 10)
	// A header that states 200 MiB before one raw block of one byte.
	liar := append(binary.LittleEndian.AppendUint32([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xa0}, 200<<20), 9, 0, 0, 'x')
	// Frames of 16 KiB that state 255 MiB, just below the limit: they have the
	// length, or the number of blocks, that such a content can need.
	stated := func(blocks ...[]byte) []byte {
		head := binary.LittleEndian.AppendUint32([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xa0}, 255<<20)
		return append(head, bytes.Join(blocks, nil)...)
	}
	const long = 16 << 10
	block := func(kind, last int, data []byte) []byte {
		v := len(data)<<3 | kind<<1 | last
		return append([]byte{byte(v), byte(v >> 8), byte(v >> 16)}, data...)
	}
	const raw, compressed = 0, 2
	oneBlock := stated(block(raw, 1, make([]byte, long)))
	// Compressed blocks without a literal and without a sequence.
	empty := bytes.Repeat(block(compressed, 0, []byte{0, 0}), long/5)
	emptyBlocks := stated(empty, block(raw, 1, nil))
	// A sequence is announced, but its bits are missing.
	badBlocks := stated(bytes.Repeat(block(compressed, 0, []byte{0, 1, 0}), long/6), block(raw, 1, nil))
	for name, tc := range map[string]struct {
		payload []byte
		want    int
		err     error
	}{
		"no content size":                 {streamedFrame(t, text), len(text), nil},
		"false content size":              {liar, 0, ErrMalformed},
		"false content size, second":      {append(frame(t, text), liar...), 0, ErrMalformed},
		"false size, one long block":      {oneBlock, 0, ErrMalformed},
		"false size, second frame":        {append(frame(t, text), oneBlock...), 0, ErrMalformed},
		"false size, empty blocks":        {emptyBlocks, 0, ErrMalformed},
		"false size, bad blocks":          {badBlocks, 0, ErrMalformed},
		"false size, cut frame":           {stated(empty), 0, ErrMalformed},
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

// TestDecompressFirstRoom checks that a frame of 16 MiB that states 255 MiB and is
// damaged in its first block costs a small part of the size that it states. Its own
// length, times a ratio that sound frames have, would cover that size.
func TestDecompressFirstRoom(t *testing.T) {
	const stated, blocks, blockSize = 255 << 20, 128, 128 << 10
	dec := testCodec(t).dec
	payload := binary.LittleEndian.AppendUint32([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xa0}, stated)
	// The first block is compressed and announces a sequence without its bits.
	const damaged = 3<<3 | 2<<1
	payload = append(payload, damaged, 0, 0, 0, 1, 0)
	for i := range blocks {
		v := blockSize << 3
		if i == blocks-1 {
			v |= 1
		}
		payload = append(payload, byte(v), byte(v>>8), byte(v>>16))
		payload = append(payload, make([]byte, blockSize)...)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := decodeZstd("open", dec, payload)
	runtime.ReadMemStats(&after)
	assertTyped(t, err, ErrMalformed)
	if got != nil {
		t.Fatalf("%d bytes returned with the error", len(got))
	}
	// The copy of the frame without its size takes the frame's length.
	most := uint64(len(payload) + firstRoom + 4<<20)
	if used := after.TotalAlloc - before.TotalAlloc; used > most {
		t.Fatalf("%d bytes allocated for a payload of %d that states %d, want at most %d", used, len(payload), stated, most)
	}
}

// TestDecompressHighRatio opens frames whose content is far longer than they
// are, and refuses the same frames with another content size.
func TestDecompressHighRatio(t *testing.T) {
	dec := testCodec(t).dec
	text := repeatedText(20 << 20)
	// The first is a single segment, and the second states a window.
	short, long := frame(t, text[:5<<20]), frame(t, text)
	for name, tc := range map[string]struct{ payload, want []byte }{
		"single segment": {short, text[:5<<20]},
		"with a window":  {long, text},
		"two frames":     {slices.Concat(short, long), slices.Concat(text[:5<<20], text)},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := decodeZstd("open", dec, tc.payload)
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Fatalf("got %d bytes, error %v; want the %d bytes written", len(got), err, len(tc.want))
			}
		})
	}
	for name, payload := range map[string][]byte{"single segment": short, "with a window": long} {
		var h zstd.Header
		if err := h.Decode(payload); err != nil || len(payload) > int(h.FrameContentSize/256) || h.SingleSegment != (name == "single segment") {
			t.Fatalf("%s: %d bytes with header %+v, %v", name, len(payload), h, err)
		}
		for _, size := range []uint64{h.FrameContentSize - 1, h.FrameContentSize + 1, 2 * h.FrameContentSize, 2 << 20} {
			liar := bytes.Clone(payload)
			binary.LittleEndian.PutUint32(liar[h.HeaderSize-4:], uint32(size))
			got, err := decodeZstd("open", dec, liar)
			assertTyped(t, err, ErrMalformed)
			if got != nil {
				t.Fatalf("%s: %d bytes returned with the error", name, len(got))
			}
		}
	}
}

// fourStreamFrame returns plain, of 256 to 1023 bytes, as one zstd frame of only
// Huffman-coded literals in four streams. This package's writer uses one stream
// for so few literals, but other writers use four.
func fourStreamFrame(t testing.TB, plain []byte) []byte {
	t.Helper()
	literals, _, err := huff0.Compress4X(plain, &huff0.Scratch{TableLog: 8})
	if err != nil {
		t.Fatalf("Compress4X: %v", err)
	}
	// Single segment, with a content size of two bytes that counts from 256.
	out := binary.LittleEndian.AppendUint16([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x60}, uint16(len(plain)-256))
	le24 := func(b []byte, v int) []byte { return append(b, byte(v), byte(v>>8), byte(v>>16)) }
	const blockCompressed = 2
	// The last block, compressed: a literals section and no sequences.
	out = le24(out, 1|blockCompressed<<1|(3+len(literals)+1)<<3)
	out = le24(out, 2|1<<2|len(plain)<<4|len(literals)<<14)
	return append(append(out, literals...), 0)
}

// TestPlaintextGoneAfterTwoCollections checks how long decoded bytes can outlive
// a closed codec. The library decodes few literals in four streams through a
// buffer from a sync.Pool, which can still hold them after one collection and
// drops them in the second. The heap dump shows every object not yet freed.
func TestPlaintextGoneAfterTwoCollections(t *testing.T) {
	const runs, size = 16, 600
	secret := func(seed uint64) []byte {
		rng := rand.New(rand.NewPCG(seed, 220))
		b := make([]byte, size)
		for i := range b {
			b[i] = 'a' + byte(min(rng.IntN(16), rng.IntN(16)))
		}
		return b
	}
	payloads := make([][]byte, 0, 2*runs)
	for i := range uint64(runs) {
		first, second := fourStreamFrame(t, secret(2*i)), fourStreamFrame(t, secret(2*i+1))
		payloads = append(payloads, first, second, slices.Concat(second, first))
	}
	c, err := newCodec()
	if err != nil {
		t.Fatalf("newCodec: %v", err)
	}
	for i, payload := range payloads {
		if got, err := c.decompress("open", CompressionZstd, payload); err != nil || len(got) < size {
			t.Fatalf("payload %d: %d bytes, %v", i, len(got), err)
		}
	}
	c.close()

	dump, err := os.Create(filepath.Join(t.TempDir(), "heap"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer func() { _ = dump.Close() }()
	runtime.GC()
	runtime.GC()
	debug.WriteHeapDump(dump.Fd())
	heap, err := os.ReadFile(dump.Name())
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	for i := range uint64(2 * runs) {
		// A part of the first of the four streams the literals are split into.
		if part := secret(i)[16:48]; bytes.Contains(heap, part) {
			t.Fatalf("the heap holds bytes of plaintext %d two collections after the codec was closed", i)
		}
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

// TestFrameLen checks the length of a frame against headers that end at, one byte
// before and far after the end of the payload.
func TestFrameLen(t *testing.T) {
	payload := make([]byte, 32)
	// A raw block of 5 bytes at 6, then a last block that repeats one byte.
	payload[6] = 5 << 3
	payload[14] = 1 | blockRLE<<1 | 7<<3
	for _, tc := range []struct {
		name   string
		header zstd.Header
		length int
		want   int64
	}{
		{"blocks", zstd.Header{HeaderSize: 6}, 32, 18},
		{"blocks to the end", zstd.Header{HeaderSize: 6}, 18, 18},
		{"cut last block", zstd.Header{HeaderSize: 6}, 17, 0},
		{"cut block header", zstd.Header{HeaderSize: 6}, 16, 0},
		{"no block header", zstd.Header{HeaderSize: 6}, 6, 0},
		{"checksum to the end", zstd.Header{HeaderSize: 6, HasCheckSum: true}, 22, 22},
		{"cut checksum", zstd.Header{HeaderSize: 6, HasCheckSum: true}, 21, 0},
		{"skippable", zstd.Header{HeaderSize: 8, Skippable: true, SkippableSize: 24}, 32, 32},
		{"cut skippable", zstd.Header{HeaderSize: 8, Skippable: true, SkippableSize: 25}, 32, 0},
		{"skippable over an int32", zstd.Header{HeaderSize: 8, Skippable: true, SkippableSize: math.MaxInt32}, 32, 0},
		{"largest skippable", zstd.Header{HeaderSize: 8, Skippable: true, SkippableSize: math.MaxUint32}, 32, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := frameLen(payload[:tc.length], &tc.header)
			if got != tc.want || (tc.want == 0) != errors.Is(err, errCutFrame) {
				t.Fatalf("got %d, error %v; want %d", got, err, tc.want)
			}
		})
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
	twice := append(bytes.Clone(skippable), skippable...)
	damaged := [][]byte{random, skippable, twice}
	for n := range whole {
		damaged = append(damaged, whole[:n], append(bytes.Clone(skippable), whole[:n]...))
	}
	for n := range skippable {
		damaged = append(damaged, skippable[:n], append(bytes.Clone(skippable), skippable[:n]...))
	}
	// A skippable frame that states more bytes than follow it, a data frame
	// among them.
	damaged = append(damaged, append([]byte{0x50, 0x2a, 0x4d, 0x18, 0xff, 0xff, 0xff, 0xff}, whole...))
	c := testCodec(t)
	for _, payload := range damaged {
		got, err := c.decompress("open", CompressionZstd, payload)
		assertTyped(t, err, ErrMalformed)
		if got != nil {
			t.Fatalf("%d bytes returned with the error", len(got))
		}
	}
}
