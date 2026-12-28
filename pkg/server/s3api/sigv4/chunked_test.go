// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package sigv4

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

// Signatures of the two chunked examples in the Amazon S3 API reference.
const (
	docSeed   = "4f232c4386841ef735655705268965c44a0e4690baa4adea153f7db9fa80a0a9"
	docChunk1 = "ad80c730a21e5b8d04586a2213dd63b9a0e99e0e2307b0ade35a65485a288648"
	docChunk2 = "0055627c9e194cb4542bae2aa5492e3c1575bbb81b612b7d234b86a503ef5497"
	docChunk3 = "b6c6ea8a5354eaf15b3cb7646744f4275b71ea724fed81ceb9323e279d449df9"

	docTrailerSeed   = "106e2a8a18243abcf37539882f36619c00e2dfc72633413f02d3b74544bfeb8e"
	docTrailerChunk1 = "b474d8862b1487a5145d686f57f013e54db672cee1c953b3010fb58501ef5aa2"
	docTrailerChunk2 = "1c1344b170168f8e65b41376b44b20fe354e373826ccbbe2c1d40a8cae51e5c7"
	docTrailerChunk3 = "2ca2aba2005185cf7159c6277faf83795951dd77a3a99e6e65d5c9f85863f992"
	docTrailer       = "d81f82fc3505edab99d459891051a732e8730629a2e4a59689829ca17fe2e435"
)

func docHeaders(body, mode string, extra ...string) []string {
	return append([]string{
		"Host: s3.amazonaws.com", "x-amz-date: 20130524T000000Z", "x-amz-storage-class: REDUCED_REDUNDANCY",
		"x-amz-content-sha256: " + mode, "Content-Encoding: aws-chunked", "x-amz-decoded-content-length: 66560",
		"Content-Length: " + strconv.Itoa(len(body)),
	}, extra...)
}

func signedChunk(data, signature string) string {
	return fmt.Sprintf("%x;chunk-signature=%s\r\n%s\r\n", len(data), signature, data)
}

// TestChunkedPublishedVectors runs the two chunked uploads of the Amazon S3 API
// reference: 65536 bytes, 1024 bytes and the final chunk.
func TestChunkedPublishedVectors(t *testing.T) {
	first, second := strings.Repeat("a", 65536), strings.Repeat("a", 1024)

	t.Run("signed chunks", func(t *testing.T) {
		body := signedChunk(first, docChunk1) + signedChunk(second, docChunk2) + signedChunk("", docChunk3)
		headers := docHeaders(body, payloadStreaming, authorization(
			"content-encoding;content-length;host;x-amz-content-sha256;x-amz-date;"+
				"x-amz-decoded-content-length;x-amz-storage-class", docSeed))
		res, err := newVerifier(t, docTime).Verify(received(t, "PUT /examplebucket/chunkObject.txt", headers, body))
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if res.ContentLength != 66560 {
			t.Errorf("ContentLength = %d", res.ContentLength)
		}
		if got := readAll(t, res); string(got) != first+second {
			t.Errorf("body has %d bytes and differs", len(got))
		}
	})

	t.Run("signed chunks and trailer", func(t *testing.T) {
		// The line end behind the checksum is the one the reference shows.
		body := signedChunk(first, docTrailerChunk1) + signedChunk(second, docTrailerChunk2) +
			"0;chunk-signature=" + docTrailerChunk3 + "\r\n" +
			"x-amz-checksum-crc32c:sOO8/Q==\n\r\nx-amz-trailer-signature:" + docTrailer + "\r\n\r\n"
		headers := docHeaders(body, payloadStreamingTrailer, "x-amz-trailer: x-amz-checksum-crc32c", authorization(
			"content-encoding;host;x-amz-content-sha256;x-amz-date;"+
				"x-amz-decoded-content-length;x-amz-storage-class;x-amz-trailer", docTrailerSeed))
		res, err := newVerifier(t, docTime).Verify(received(t, "PUT /examplebucket/chunkObject.txt", headers, body))
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if len(res.Trailer) != 0 {
			t.Errorf("trailer before the end of the body: %v", res.Trailer)
		}
		if got := readAll(t, res); string(got) != first+second {
			t.Errorf("body has %d bytes and differs", len(got))
		}
		if got := res.Trailer.Get("x-amz-checksum-crc32c"); got != "sOO8/Q==" {
			t.Errorf("trailer = %q", got)
		}
	})
}

const (
	testSeed = "1111111111111111111111111111111111111111111111111111111111111111"
	testCRC  = "x-amz-checksum-crc32c"
)

// testSigning is the made-up signing key of the chunk tests, 32 bytes of hex digits.
var testSigning = strings.Repeat("0123456789abcdef", sha256.Size/16)

// chain signs chunks independently of the code under test.
type chain struct{ previous string }

func (c *chain) sign(name, tail string) string {
	mac := hmac.New(sha256.New, []byte(testSigning))
	fmt.Fprintf(mac, "%s\n20130524T000000Z\n20130524/us-east-1/s3/aws4_request\n%s\n%s", name, c.previous, tail)
	c.previous = hex.EncodeToString(mac.Sum(nil))
	return c.previous
}

func digestHex(s string) string {
	d := sha256.Sum256([]byte(s))
	return hex.EncodeToString(d[:])
}

func (c *chain) header(data string) string {
	return fmt.Sprintf("%x;chunk-signature=%s\r\n", len(data),
		c.sign("AWS4-HMAC-SHA256-PAYLOAD", emptySHA256+"\n"+digestHex(data)))
}

func (c *chain) data(data string) string { return c.header(data) + data + "\r\n" }

func (c *chain) trailer(lines string) string {
	return lines + "x-amz-trailer-signature:" +
		c.sign("AWS4-HMAC-SHA256-TRAILER", digestHex(strings.ReplaceAll(lines, "\r\n", "\n"))) + "\r\n\r\n"
}

func testChunkReader(ctx context.Context, src io.Reader, mode payloadMode, length int, trailers string,
) (*chunkReader, *signingKey, error) {
	headers := map[string][]string{headerDecodedLength: {strconv.Itoa(length)}}
	if trailers != "" {
		headers[headerTrailer] = []string{trailers}
	}
	seed, _ := hex.DecodeString(testSeed)
	auth := &authentication{
		scopeDate: "20130524", scopeRegion: testRegion, scopeService: scopeService, scopeTerminator: scopeTerminator,
		date: docTime, signature: seed,
	}
	key := &signingKey{}
	copy(key.key[:], testSigning)
	c, err := newChunkReader(ctx, io.NopCloser(src), headers, auth, mode, key)
	return c, key, err
}

func TestChunkedReader(t *testing.T) {
	const payload = "hello, chunked world"
	one, two := payload[:7], payload[7:]
	signed := func(build func(c *chain) string) string { return build(&chain{previous: testSeed}) }
	good := signed(func(c *chain) string { return c.data(one) + c.data(two) + c.data("") })
	crc := testCRC + ":AAAAAA==\r\n"
	goodTrailer := signed(func(c *chain) string {
		return c.data(one) + c.data(two) + c.header("") + c.trailer(crc)
	})
	goodUnsigned := "7\r\n" + one + "\r\nd\r\n" + two + "\r\n0\r\n" + crc + "\r\n"

	tests := []struct {
		name     string
		mode     payloadMode
		body     string
		length   int // 0 means the length of payload
		trailers string
		want     error
	}{
		{name: "signed", mode: modeStreaming, body: good},
		{name: "signed trailer", mode: modeStreamingTrailer, body: goodTrailer, trailers: testCRC},
		{name: "unsigned trailer", mode: modeStreamingUnsigned, body: goodUnsigned, trailers: testCRC},
		{
			name: "unsigned trailer with the documented line end", mode: modeStreamingUnsigned, trailers: testCRC,
			body: "14\r\n" + payload + "\r\n0\r\n" + testCRC + ":AAAAAA==\n\r\n\r\n",
		},
		{
			name: "two trailers", mode: modeStreamingUnsigned, trailers: "x-amz-meta-b, " + testCRC,
			body: "14\r\n" + payload + "\r\n0\r\nx-amz-meta-b:1\r\n" + crc + "\r\n",
		},

		{name: "altered data", mode: modeStreaming, body: strings.Replace(good, "hello", "jello", 1), want: ErrSignatureMismatch},
		{name: "altered last chunk", mode: modeStreaming, body: strings.Replace(good, "world", "word!", 1), want: ErrSignatureMismatch},
		{
			name: "reordered chunks", mode: modeStreaming, want: ErrSignatureMismatch,
			body: signed(func(c *chain) string {
				a, b := c.data(one), c.data(two)
				return b + a + c.data("")
			}),
		},
		{
			name: "chunk left out", mode: modeStreaming, length: len(two), want: ErrSignatureMismatch,
			body: signed(func(c *chain) string {
				c.data(one)
				return c.data(two) + c.data("")
			}),
		},
		{
			name: "altered final signature", mode: modeStreaming, want: ErrSignatureMismatch,
			body: signed(func(c *chain) string {
				return c.data(one) + c.data(two) + "0;chunk-signature=" + testSeed + "\r\n\r\n"
			}),
		},
		{name: "cut inside data", mode: modeStreaming, body: good[:strings.Index(good, "chunked")], want: ErrIncompleteBody},
		{name: "cut inside header", mode: modeStreaming, body: good[:20], want: ErrIncompleteBody},
		{name: "empty body", mode: modeStreaming, body: "", want: ErrIncompleteBody},
		{
			name: "no final chunk", mode: modeStreaming, want: ErrIncompleteBody,
			body: signed(func(c *chain) string { return c.data(one) + c.data(two) }),
		},
		{name: "final line end missing", mode: modeStreaming, body: strings.TrimSuffix(good, "\r\n"), want: ErrIncompleteBody},
		{name: "shorter than stated", mode: modeStreaming, body: good, length: len(payload) + 1, want: ErrIncompleteBody},
		{name: "longer than stated", mode: modeStreaming, body: good, length: len(payload) - 1, want: ErrMalformedChunk},
		{name: "data after the end", mode: modeStreaming, body: good + "x", want: ErrMalformedChunk},
		{name: "chunk size overflow", mode: modeStreamingUnsigned, trailers: testCRC, body: "ffffffffffffffff\r\n", want: ErrMalformedChunk},
		{name: "chunk size signed", mode: modeStreamingUnsigned, trailers: testCRC, body: "+14\r\n" + payload, want: ErrMalformedChunk},
		{name: "chunk size missing", mode: modeStreamingUnsigned, trailers: testCRC, body: "\r\n" + payload, want: ErrMalformedChunk},
		{name: "chunk header too long", mode: modeStreamingUnsigned, trailers: testCRC, body: strings.Repeat("0", 200) + "\r\n", want: ErrMalformedChunk},
		{name: "chunk header without end", mode: modeStreamingUnsigned, trailers: testCRC, body: strings.Repeat("0", 9000), want: ErrMalformedChunk},
		{name: "chunk header with bare newline", mode: modeStreamingUnsigned, trailers: testCRC, body: "14\n" + payload, want: ErrMalformedChunk},
		{name: "unsigned chunk in signed mode", mode: modeStreaming, body: "14\r\n" + payload + "\r\n0\r\n\r\n", want: ErrMalformedChunk},
		{name: "signed chunk in unsigned mode", mode: modeStreamingUnsigned, trailers: testCRC, body: good, want: ErrMalformedChunk},
		{name: "unknown chunk extension", mode: modeStreaming, body: "14;chunk-sig=" + testSeed + "\r\n", want: ErrMalformedChunk},
		{name: "short chunk signature", mode: modeStreaming, body: "14;chunk-signature=11\r\n", want: ErrMalformedChunk},
		{name: "wrong line end after data", mode: modeStreamingUnsigned, trailers: testCRC, body: "14\r\n" + payload + "xx0\r\n" + crc + "\r\n", want: ErrMalformedChunk},

		{name: "altered trailer", mode: modeStreamingTrailer, trailers: testCRC, body: strings.Replace(goodTrailer, "AAAAAA", "BAAAAA", 1), want: ErrSignatureMismatch},
		{
			name: "trailer signature missing", mode: modeStreamingTrailer, trailers: testCRC, want: ErrMalformedTrailer,
			body: signed(func(c *chain) string { return c.data(payload) + c.header("") + crc + "\r\n" }),
		},
		{
			name: "trailer after its signature", mode: modeStreamingTrailer, trailers: testCRC, want: ErrMalformedTrailer,
			body: signed(func(c *chain) string {
				return c.data(payload) + c.header("") + "x-amz-trailer-signature:" + testSeed + "\r\n" + crc + "\r\n"
			}),
		},
		{name: "trailer cut", mode: modeStreamingTrailer, trailers: testCRC, body: strings.TrimSuffix(goodTrailer, "\r\n"), want: ErrIncompleteBody},
		{name: "trailer missing", mode: modeStreamingUnsigned, trailers: testCRC, body: "14\r\n" + payload + "\r\n0\r\n\r\n", want: ErrMalformedTrailer},
		{name: "trailer not declared", mode: modeStreamingUnsigned, trailers: "x-amz-checksum-sha256", body: goodUnsigned, want: ErrMalformedTrailer},
		{name: "trailer repeated", mode: modeStreamingUnsigned, trailers: testCRC, body: "14\r\n" + payload + "\r\n0\r\n" + crc + crc + "\r\n", want: ErrMalformedTrailer},
		{name: "trailer without colon", mode: modeStreamingUnsigned, trailers: testCRC, body: "14\r\n" + payload + "\r\n0\r\n" + testCRC + "\r\n\r\n", want: ErrMalformedTrailer},
		{name: "trailer with control character", mode: modeStreamingUnsigned, trailers: testCRC, body: "14\r\n" + payload + "\r\n0\r\n" + testCRC + ":a\rb\r\n\r\n", want: ErrMalformedTrailer},
		{name: "trailer too large", mode: modeStreamingUnsigned, trailers: testCRC, body: "14\r\n" + payload + "\r\n0\r\n" + testCRC + ":" + strings.Repeat("A", 5000) + "\r\n\r\n", want: ErrMalformedTrailer},
		{
			name: "trailers too large together", mode: modeStreamingUnsigned, trailers: "a,b", want: ErrMalformedTrailer,
			body: "14\r\n" + payload + "\r\n0\r\na:" + strings.Repeat("A", 3000) + "\r\nb:" + strings.Repeat("B", 3000) + "\r\n\r\n",
		},
	}
	readers := map[string]func(io.Reader) io.Reader{
		"whole":          func(r io.Reader) io.Reader { return r },
		"single byte":    iotest.OneByteReader,
		"data and error": iotest.DataErrReader,
	}
	for _, tt := range tests {
		for how, wrap := range readers {
			t.Run(tt.name+"/"+how, func(t *testing.T) {
				length := tt.length
				if length == 0 {
					length = len(payload)
				}
				c, key, err := testChunkReader(t.Context(), wrap(strings.NewReader(tt.body)), tt.mode, length, tt.trailers)
				if err != nil {
					t.Fatalf("newChunkReader: %v", err)
				}
				got, err := io.ReadAll(c)
				if !errors.Is(err, tt.want) {
					t.Fatalf("error = %v, want %v", err, tt.want)
				}
				if tt.want != nil && len(c.trailer) != 0 {
					t.Errorf("trailer of a refused body: %v", c.trailer)
				}
				if tt.want != nil && len(got) >= length {
					t.Errorf("all %d bytes were returned before the failure", len(got))
				}
				if tt.want == nil && string(got) != payload {
					t.Errorf("body = %q", got)
				}
				if tt.want == nil && tt.trailers != "" && c.trailer.Get(testCRC) != "AAAAAA==" {
					t.Errorf("trailer = %v", c.trailer)
				}
				if key.key != [32]byte{} {
					t.Error("the signing key was not cleared")
				}
				if _, again := c.Read(make([]byte, 1)); again == nil {
					t.Error("a read after the end succeeded")
				}
			})
		}
	}
}

func TestChunkedReaderDeclaration(t *testing.T) {
	tests := []struct {
		name     string
		mode     payloadMode
		length   string
		trailers string
		want     error
	}{
		{name: "no length", mode: modeStreaming, want: ErrMissingDecodedLength},
		{name: "negative length", mode: modeStreaming, length: "-1", want: ErrMissingDecodedLength},
		{name: "length with sign", mode: modeStreaming, length: "+1", want: ErrMissingDecodedLength},
		{name: "length overflow", mode: modeStreaming, length: "9223372036854775808", want: ErrMissingDecodedLength},
		{name: "trailer mode without trailer", mode: modeStreamingTrailer, length: "1", want: ErrMalformedTrailer},
		{name: "trailer without trailer mode", mode: modeStreaming, length: "1", trailers: testCRC, want: ErrMalformedTrailer},
		{name: "declared twice", mode: modeStreamingUnsigned, length: "1", trailers: "a,A", want: ErrMalformedTrailer},
		{name: "empty name", mode: modeStreamingUnsigned, length: "1", trailers: "a,", want: ErrMalformedTrailer},
		{name: "signature declared", mode: modeStreamingTrailer, length: "1", trailers: trailerSignature, want: ErrMalformedTrailer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headers := map[string][]string{}
			if tt.length != "" {
				headers[headerDecodedLength] = []string{tt.length}
			}
			if tt.trailers != "" {
				headers[headerTrailer] = []string{tt.trailers}
			}
			_, err := newChunkReader(t.Context(), http.NoBody, headers, &authentication{}, tt.mode, &signingKey{})
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestChunkedReaderClearsKey covers a handler that stops early: the key goes
// away on Close and when the request context ends.
func TestChunkedReaderClearsKey(t *testing.T) {
	c := &chain{previous: testSeed}
	body := c.data("hello") + c.data("world") + c.data("")

	t.Run("close", func(t *testing.T) {
		r, key, err := testChunkReader(t.Context(), strings.NewReader(body), modeStreaming, 10, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.ReadFull(r, make([]byte, 3)); err != nil {
			t.Fatal(err)
		}
		if err = r.Close(); err != nil {
			t.Fatal(err)
		}
		if key.key != [32]byte{} {
			t.Error("the signing key was not cleared")
		}
		if _, err = r.Read(make([]byte, 1)); !errors.Is(err, http.ErrBodyReadAfterClose) {
			t.Errorf("read after close = %v", err)
		}
	})

	t.Run("context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		r, key, err := testChunkReader(ctx, strings.NewReader(body), modeStreaming, 10, "")
		if err != nil {
			t.Fatal(err)
		}
		cleared := make(chan struct{})
		context.AfterFunc(ctx, func() {
			for {
				if _, err := key.sign(""); err != nil {
					close(cleared)
					return
				}
			}
		})
		cancel()
		<-cleared
		if _, err = io.ReadAll(r); !errors.Is(err, errKeyCleared) {
			t.Errorf("read after the request ended = %v", err)
		}
	})
}

// TestChunkedReaderSourceError keeps an error of the server, such as its size
// limit, visible to the handler.
func TestChunkedReaderSourceError(t *testing.T) {
	broken := errors.New("connection reset")
	c := &chain{previous: testSeed}
	src := io.MultiReader(strings.NewReader(c.data("hello")), iotest.ErrReader(broken))
	r, _, err := testChunkReader(t.Context(), src, modeStreaming, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.ReadAll(r); !errors.Is(err, broken) {
		t.Errorf("error = %v, want %v", err, broken)
	}
}

func FuzzChunkedReader(f *testing.F) {
	c := &chain{previous: testSeed}
	f.Add([]byte(c.data("hello")+c.data("world")+c.data("")), uint8(modeStreaming), uint16(10))
	c = &chain{previous: testSeed}
	f.Add([]byte(c.data("helloworld")+c.header("")+c.trailer(testCRC+":AAAAAA==\r\n")), uint8(modeStreamingTrailer), uint16(10))
	f.Add([]byte("a\r\nhelloworld\r\n0\r\n"+testCRC+":AAAAAA==\n\r\n\r\n"), uint8(modeStreamingUnsigned), uint16(10))
	f.Add([]byte("0\r\n\r\n"), uint8(modeStreamingUnsigned), uint16(0))
	f.Fuzz(func(t *testing.T, body []byte, mode uint8, length uint16) {
		m := modeStreaming + payloadMode(mode%3)
		trailers := testCRC
		if m == modeStreaming {
			trailers = ""
		}
		r, _, err := testChunkReader(t.Context(), bytes.NewReader(body), m, int(length), trailers)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		switch {
		case err == nil && len(got) != int(length):
			t.Errorf("accepted %d bytes, stated length %d", len(got), length)
		case err == nil && m != modeStreaming && r.trailer.Get(testCRC) == "" && len(r.trailer) != 1:
			t.Errorf("accepted without the declared trailer: %v", r.trailer)
		case err != nil && length > 0 && len(got) >= int(length):
			t.Errorf("returned all %d bytes and then %v", len(got), err)
		}
	})
}
