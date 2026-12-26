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
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"hash"
	"io"
	"net/http"
)

// The values of x-amz-content-sha256 that are not a digest.
const (
	payloadUnsigned            = "UNSIGNED-PAYLOAD"
	payloadStreaming           = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	payloadStreamingTrailer    = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER"
	payloadStreamingUnsigned   = "STREAMING-UNSIGNED-PAYLOAD-TRAILER"
	payloadStreamingV4A        = "STREAMING-AWS4-ECDSA-P256-SHA256-PAYLOAD"
	payloadStreamingV4ATrailer = "STREAMING-AWS4-ECDSA-P256-SHA256-PAYLOAD-TRAILER"
)

var (
	// ErrPayloadMismatch reports a body whose SHA-256 is not the signed one.
	ErrPayloadMismatch = errors.New("sigv4: payload digest does not match")

	// ErrIncompleteBody reports a body that ends before its stated length.
	ErrIncompleteBody = errors.New("sigv4: incomplete body")
)

// payloadMode is how the body of a request is protected.
type payloadMode int

const (
	modeDigest payloadMode = iota
	modeUnsigned
	modeStreaming
	modeStreamingTrailer
	modeStreamingUnsigned
)

// unsigned reports whether nothing but TLS protects the payload.
func (m payloadMode) unsigned() bool {
	return m == modeUnsigned || m == modeStreamingUnsigned
}

func parsePayload(value string) (payloadMode, error) {
	switch value {
	case payloadUnsigned:
		return modeUnsigned, nil
	case payloadStreaming:
		return modeStreaming, nil
	case payloadStreamingTrailer:
		return modeStreamingTrailer, nil
	case payloadStreamingUnsigned:
		return modeStreamingUnsigned, nil
	case payloadStreamingV4A, payloadStreamingV4ATrailer:
		return 0, ErrNotImplemented
	}
	if _, ok := decodeDigest(value); !ok {
		return 0, ErrInvalidPayloadMode
	}
	return modeDigest, nil
}

// newPayloadReader returns the reader that checks the body of r.
func newPayloadReader(r *http.Request, mode payloadMode, payload string) (io.ReadCloser, error) {
	src := r.Body
	if src == nil {
		src = http.NoBody
	}
	switch mode {
	case modeUnsigned:
		return src, nil
	case modeDigest:
		want, _ := decodeDigest(payload)
		body := &digestReader{src: src, want: want, sum: sha256.New(), left: r.ContentLength}
		if body.left == 0 {
			// Nothing will be read from an empty body, so check it now.
			if err := body.check(); err != nil {
				return nil, err
			}
			body.err = io.EOF
		}
		return body, nil
	default:
		return nil, ErrNotImplemented
	}
}

// digestReader compares the SHA-256 of a body with the signed one.
type digestReader struct {
	src  io.ReadCloser
	want []byte
	sum  hash.Hash
	left int64 // negative when the length is not known
	err  error
}

// Read implements io.Reader. When the length is known the digest is checked
// with the last bytes, which are held back if it is wrong: a caller that stops
// at the stated length still sees the failure.
func (d *digestReader) Read(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if d.left > 0 && int64(len(p)) > d.left {
		p = p[:d.left]
	}
	n, err := d.src.Read(p)
	d.sum.Write(p[:n])
	if d.left > 0 {
		d.left -= int64(n)
		if err == nil && d.left == 0 {
			err = io.EOF
		}
	}
	if errors.Is(err, io.EOF) && d.left > 0 {
		err = ErrIncompleteBody
	}
	if !errors.Is(err, io.EOF) {
		d.err = err
		return n, err
	}
	if d.err = d.check(); d.err != nil {
		return 0, d.err
	}
	d.err = io.EOF
	return n, io.EOF
}

func (d *digestReader) check() error {
	if subtle.ConstantTimeCompare(d.sum.Sum(nil), d.want) != 1 {
		return ErrPayloadMismatch
	}
	return nil
}

// Close closes the request body.
func (d *digestReader) Close() error {
	return d.src.Close()
}
