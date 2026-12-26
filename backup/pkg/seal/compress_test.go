package seal

import (
	"bytes"
	"strings"
	"testing"
)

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
