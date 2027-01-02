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
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxChunkHeader bounds the line in front of a chunk. A signed one with a
	// size of 16 digits has 99 bytes.
	maxChunkHeader = 128

	// maxTrailer bounds the whole trailer section.
	maxTrailer = 4096

	chunkAlgorithm   = "AWS4-HMAC-SHA256-PAYLOAD"
	trailerAlgorithm = "AWS4-HMAC-SHA256-TRAILER"

	chunkSignature   = "chunk-signature="
	trailerSignature = "x-amz-trailer-signature"

	headerDecodedLength = "x-amz-decoded-content-length"
	headerTrailer       = "x-amz-trailer"
)

var (
	// ErrMissingDecodedLength reports a streamed payload without a valid
	// x-amz-decoded-content-length.
	ErrMissingDecodedLength = errors.New("sigv4: missing or invalid x-amz-decoded-content-length")

	// ErrMalformedChunk reports chunk framing that cannot be parsed, or that
	// carries more than the stated length.
	ErrMalformedChunk = errors.New("sigv4: malformed chunk")

	// ErrMalformedTrailer reports a trailer that cannot be parsed, is too
	// large, or differs from what x-amz-trailer declares.
	ErrMalformedTrailer = errors.New("sigv4: malformed trailer")
)

// chunkSigner checks a chain of signatures, each made over the one before it.
type chunkSigner struct {
	key      *signingKey
	date     string
	scope    string
	previous string
}

// verify compares want with the signature over tail and moves the chain on.
func (s *chunkSigner) verify(name, tail string, want []byte) error {
	got, err := s.key.sign(name + "\n" + s.date + "\n" + s.scope + "\n" + s.previous + "\n" + tail)
	if err != nil {
		return err
	}
	if !hmac.Equal(got, want) {
		return ErrSignatureMismatch
	}
	s.previous = hex.EncodeToString(got)
	return nil
}

// chunkReader decodes an aws-chunked body and checks its framing, signatures
// and length.
type chunkReader struct {
	src      io.ReadCloser
	buf      *bufio.Reader
	signer   *chunkSigner // nil when the chunks are not signed
	declared []string     // trailer names; nil when there is no trailer section
	trailer  http.Header  // filled in once the trailer has been checked
	sum      hash.Hash
	want     []byte // signature of the current chunk
	chunk    int64  // bytes of the current chunk not read yet
	left     int64  // bytes of the payload no chunk has announced yet
	err      error
	release  func()
}

// newChunkReader returns the reader of a streamed payload. It takes over key
// and clears it when the body ends, is closed, or its request is done.
func newChunkReader(ctx context.Context, src io.ReadCloser, headers map[string][]string,
	auth *authentication, mode payloadMode, key *signingKey,
) (*chunkReader, error) {
	length, err := decodedLength(headers)
	if err != nil {
		return nil, err
	}
	declared, err := declaredTrailers(headers, mode)
	if err != nil {
		return nil, err
	}
	c := &chunkReader{
		src:      src,
		buf:      bufio.NewReaderSize(src, maxTrailer),
		declared: declared,
		trailer:  make(http.Header, len(declared)),
		sum:      sha256.New(),
		left:     length,
	}
	if mode == modeStreamingUnsigned {
		key.clear()
		c.release = func() {}
		return c, nil
	}
	c.signer = &chunkSigner{
		key:      key,
		date:     auth.date.Format(dateFormat),
		scope:    auth.scope(),
		previous: hex.EncodeToString(auth.signature),
	}
	stop := context.AfterFunc(ctx, key.clear)
	c.release = func() {
		stop()
		key.clear()
	}
	return c, nil
}

func decodedLength(headers map[string][]string) (int64, error) {
	value, _, err := single(headers, headerDecodedLength)
	if err != nil {
		return 0, err
	}
	n, ok := parseSize(value, 10)
	if !ok {
		return 0, ErrMissingDecodedLength
	}
	return n, nil
}

// parseSize parses a size that is written in digits only, without a sign.
func parseSize(s string, base int) (int64, bool) {
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") {
		return 0, false
	}
	n, err := strconv.ParseInt(s, base, 64)
	return n, err == nil
}

// declaredTrailers returns the names in x-amz-trailer. The header and the
// payload mode must agree on whether there is a trailer.
func declaredTrailers(headers map[string][]string, mode payloadMode) ([]string, error) {
	values, ok := headers[headerTrailer]
	if ok != (mode != modeStreaming) {
		return nil, ErrMalformedTrailer
	}
	if !ok {
		return nil, nil
	}
	var names []string
	for name := range strings.SplitSeq(strings.Join(values, ","), ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		if !isLowerToken(name) || name == trailerSignature || slices.Contains(names, name) {
			return nil, ErrMalformedTrailer
		}
		names = append(names, name)
	}
	return names, nil
}

// Read implements io.Reader. The last bytes of the payload are returned only
// after the final chunk and the trailer have been checked, so a caller that
// stops at the stated length still sees a failure.
func (c *chunkReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if c.chunk == 0 {
		if err := c.next(); err != nil {
			return 0, c.end(err)
		}
	}
	if int64(len(p)) > c.chunk {
		p = p[:c.chunk]
	}
	n, err := c.buf.Read(p)
	c.sum.Write(p[:n])
	c.chunk -= int64(n)
	if err != nil {
		return n, c.end(incomplete(err))
	}
	if c.chunk > 0 {
		return n, nil
	}
	if err = c.endChunk(); err != nil {
		return 0, c.end(err)
	}
	if c.left > 0 {
		return n, nil
	}
	if err = c.next(); !errors.Is(err, io.EOF) {
		return 0, c.end(err)
	}
	return n, c.end(io.EOF)
}

// Close clears the signing key and closes the request body.
func (c *chunkReader) Close() error {
	c.release()
	if c.err == nil {
		c.err = http.ErrBodyReadAfterClose
	}
	return c.src.Close()
}

// end records how the body ended. The key has no use after that.
func (c *chunkReader) end(err error) error {
	c.err = err
	c.release()
	return err
}

// next reads the header of the next chunk. It returns io.EOF when that was the
// final one and everything after it is in order.
func (c *chunkReader) next() error {
	line, err := c.line(maxChunkHeader, ErrMalformedChunk)
	if err != nil {
		return err
	}
	digits, signature, signed := strings.Cut(line, ";")
	if signed != (c.signer != nil) {
		return ErrMalformedChunk
	}
	if signed {
		value, ok := strings.CutPrefix(signature, chunkSignature)
		if !ok {
			return ErrMalformedChunk
		}
		if c.want, ok = decodeDigest(value); !ok {
			return ErrMalformedChunk
		}
	}
	size, ok := parseSize(digits, 16)
	if !ok {
		return ErrMalformedChunk
	}
	if size > c.left {
		return fmt.Errorf("%w: more data than the decoded length", ErrMalformedChunk)
	}
	c.sum.Reset()
	if size > 0 {
		c.chunk = size
		c.left -= size
		return nil
	}

	if c.left > 0 {
		return ErrIncompleteBody
	}
	if err = c.verifyChunk(); err != nil {
		return err
	}
	if c.declared != nil {
		err = c.readTrailer()
	} else {
		err = c.lineEnd()
	}
	if err != nil {
		return err
	}
	switch _, err = c.buf.ReadByte(); {
	case err == nil:
		return fmt.Errorf("%w: data after the final chunk", ErrMalformedChunk)
	case errors.Is(err, io.EOF):
		return io.EOF
	default:
		return incomplete(err)
	}
}

// endChunk checks the line end and the signature of a chunk just read.
func (c *chunkReader) endChunk() error {
	if err := c.lineEnd(); err != nil {
		return err
	}
	return c.verifyChunk()
}

func (c *chunkReader) verifyChunk() error {
	if c.signer == nil {
		return nil
	}
	empty := sha256.Sum256(nil)
	return c.signer.verify(chunkAlgorithm,
		hex.EncodeToString(empty[:])+"\n"+hex.EncodeToString(c.sum.Sum(nil)), c.want)
}

// readTrailer reads the trailer section up to its empty line and checks it
// against the declared names and, for signed chunks, its signature.
func (c *chunkReader) readTrailer() error {
	values := make(map[string]string, len(c.declared))
	var signature []byte
	for budget := maxTrailer; ; {
		line, err := c.trailerLine(&budget)
		if err != nil {
			return err
		}
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.ToLower(name), strings.TrimSpace(value)
		if !ok || signature != nil || !printable(value) {
			return ErrMalformedTrailer
		}
		if name == trailerSignature && c.signer != nil {
			if signature, ok = decodeDigest(value); !ok {
				return ErrMalformedTrailer
			}
			continue
		}
		if _, dup := values[name]; dup || !slices.Contains(c.declared, name) {
			return ErrMalformedTrailer
		}
		values[name] = value
	}
	if len(values) != len(c.declared) || (c.signer != nil && signature == nil) {
		return ErrMalformedTrailer
	}
	if c.signer != nil {
		slices.Sort(c.declared)
		var canonical strings.Builder
		for _, name := range c.declared {
			canonical.WriteString(name + ":" + values[name] + "\n")
		}
		digest := sha256.Sum256([]byte(canonical.String()))
		if err := c.signer.verify(trailerAlgorithm, hex.EncodeToString(digest[:]), signature); err != nil {
			return err
		}
	}
	for name, value := range values {
		c.trailer.Set(name, value)
	}
	return nil
}

// trailerLine reads one line of the trailer section. The Amazon S3 API
// reference ends a trailer with "\n\r\n", and some clients send just that, so
// it counts as one line end beside "\r\n".
func (c *chunkReader) trailerLine(budget *int) (string, error) {
	raw, err := c.rawLine(*budget, ErrMalformedTrailer)
	if err != nil {
		return "", err
	}
	*budget -= len(raw)
	if line, ok := strings.CutSuffix(raw, "\r\n"); ok {
		return line, nil
	}
	line := strings.TrimSuffix(raw, "\n")
	if line == "" {
		return "", ErrMalformedTrailer
	}
	if after, _ := c.buf.Peek(2); bytes.Equal(after, []byte("\r\n")) {
		if _, err = c.buf.Discard(2); err != nil {
			return "", incomplete(err)
		}
	}
	return line, nil
}

// line reads a line that ends in "\r\n" and returns it without that.
func (c *chunkReader) line(limit int, tooLong error) (string, error) {
	raw, err := c.rawLine(limit, tooLong)
	if err != nil {
		return "", err
	}
	line, ok := strings.CutSuffix(raw, "\r\n")
	if !ok || line == "" {
		return "", tooLong
	}
	return line, nil
}

// rawLine reads up to and including the next "\n", and at most limit bytes.
func (c *chunkReader) rawLine(limit int, tooLong error) (string, error) {
	raw, err := c.buf.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) || len(raw) > limit {
		return "", tooLong
	}
	if err != nil {
		return "", incomplete(err)
	}
	return string(raw), nil
}

// lineEnd reads the "\r\n" behind the data of a chunk.
func (c *chunkReader) lineEnd() error {
	var end [2]byte
	if _, err := io.ReadFull(c.buf, end[:]); err != nil {
		return incomplete(err)
	}
	if end != [2]byte{'\r', '\n'} {
		return ErrMalformedChunk
	}
	return nil
}

// incomplete turns an early end of the body into ErrIncompleteBody. Any other
// error, such as a size limit or a timeout of the server, stays as it is.
func incomplete(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return ErrIncompleteBody
	}
	return err
}

func printable(s string) bool {
	for i := range len(s) {
		if s[i] < ' ' || s[i] == 0x7f {
			return false
		}
	}
	return true
}
