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

//go:build gcpstorage

package gcs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"cloud.google.com/go/storage"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// GCS implements common.RangeReader.
var _ common.RangeReader = (*GCS)(nil)

// rangeRestarts is how often GetRange starts again when the object changes
// between the read of its attributes and the read of its bytes.
const rangeRestarts = 3

// GetRange implements common.RangeReader. The size and the ETag come from the
// object's attributes, and the bytes are read on the condition that the object
// still has the generation and metageneration of those attributes. When it has
// not, the call starts again from the attributes, at most rangeRestarts times;
// after that the error wraps common.ErrUnavailable.
//
// Attributes without a generation, a metageneration or an ETag are refused with
// an error wrapping common.ErrNotSupported. So is an answer that is not the
// range asked for or not of the revision of the attributes.
//
// Size counts the stored bytes, so a range of a gzip-encoded object is a range
// of its compressed bytes.
func (g *GCS) GetRange(ctx context.Context, key string, r common.ByteRange) (*common.RangeResult, error) {
	if g.client == nil {
		return nil, common.ErrNotConfigured
	}
	if err := g.requireBucket(); err != nil {
		return nil, err
	}
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	// Resolve refuses an invalid range whatever the size, so it is checked
	// here before the object is looked up.
	if _, _, err := r.Resolve(0); errors.Is(err, common.ErrInvalidArgument) {
		return nil, err
	}

	obj := g.client.Bucket(g.bucket).Object(key)
	for restarts := 0; ; restarts++ {
		res, err := readRange(ctx, obj, r)
		if err == nil {
			return res, nil
		}
		if statusCode(err) != http.StatusPreconditionFailed {
			return nil, objectError(err, key)
		}
		if restarts == rangeRestarts {
			return nil, fmt.Errorf("%w: %s keeps changing: %w", common.ErrUnavailable, key, err)
		}
	}
}

// readRange makes one attempt at a ranged read. The error is a 412 answer of
// the service when the object changed after its attributes were read.
func readRange(ctx context.Context, obj gcsObject, r common.ByteRange) (*common.RangeResult, error) {
	attrs, err := obj.Attrs(ctx)
	if err != nil {
		return nil, err
	}
	// The SDK sends no condition for a zero generation or metageneration, so
	// the bytes could be of another revision than the size.
	if attrs.Generation <= 0 || attrs.Metageneration <= 0 || strings.Trim(attrs.Etag, `"`) == "" {
		return nil, fmt.Errorf("%w: the object's attributes name generation %d, metageneration %d and ETag %q",
			common.ErrNotSupported, attrs.Generation, attrs.Metageneration, attrs.Etag)
	}
	offset, length, err := r.Resolve(attrs.Size)
	if err != nil {
		return nil, err
	}
	body, err := obj.NewRangeReader(ctx, attrs.Generation, attrs.Metageneration, offset, length)
	if err != nil {
		return nil, err
	}
	if answer, ok := body.(*storage.Reader); ok {
		if err := checkRangeAnswer(answer, attrs, offset, length); err != nil {
			_ = body.Close()
			return nil, err
		}
	}
	return &common.RangeResult{
		Body:   &exactBody{body: body, left: length},
		Offset: offset,
		Length: length,
		Size:   attrs.Size,
		ETag:   attrs.Etag,
	}, nil
}

// checkRangeAnswer returns an error wrapping common.ErrNotSupported unless the
// answer carries the length stored bytes from offset on of the revision attrs
// describes.
//
// The SDK does not hand on the HTTP status. It gives the size the Content-Range
// names for a 206, and the Content-Length for a 200, so the whole object in
// place of a part of it has another size or another length than asked for.
func checkRangeAnswer(answer *storage.Reader, attrs *storage.ObjectAttrs, offset, length int64) error {
	got := answer.Attrs
	// Remain is 0 for an answer without a Content-Length.
	remain := answer.Remain()
	if got.Size != attrs.Size || got.StartOffset != offset || got.Decompressed || (remain != 0 && remain != length) {
		return fmt.Errorf("%w: the endpoint answers the range of %d bytes from %d on of %d bytes with %d bytes from %d on of %d bytes",
			common.ErrNotSupported, length, offset, attrs.Size, remain, got.StartOffset, got.Size)
	}
	// An endpoint that ignores the conditions can answer with another
	// revision. Not every endpoint names the metageneration in its answer.
	if got.Generation != attrs.Generation || (got.Metageneration != 0 && got.Metageneration != attrs.Metageneration) {
		return fmt.Errorf("%w: the endpoint answers a range of generation %d, metageneration %d with generation %d, metageneration %d",
			common.ErrNotSupported, attrs.Generation, attrs.Metageneration, got.Generation, got.Metageneration)
	}
	return nil
}

// exactBody hands on exactly the bytes of the range. An answer without a
// Content-Length can carry fewer, which is an error wrapping
// io.ErrUnexpectedEOF, or more, which is an error wrapping
// common.ErrNotSupported.
//
// The Read after the last byte of the range looks for a further one. The Read
// that returns the last byte does not, so a caller that reads the length of the
// range and closes the body never waits for the end of the answer.
type exactBody struct {
	body io.ReadCloser
	left int64
	end  error // what follows the range, once it is known
}

func (b *exactBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		return 0, b.readEnd()
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.body.Read(p)
	b.left -= int64(n)
	if errors.Is(err, io.EOF) && b.left > 0 {
		return n, fmt.Errorf("%w: the answer ends %d bytes before the end of the range", io.ErrUnexpectedEOF, b.left)
	}
	return n, err
}

// readEnd returns io.EOF when the answer ends with the range.
func (b *exactBody) readEnd() error {
	if b.end != nil {
		return b.end
	}
	var next [1]byte
	n, err := b.body.Read(next[:])
	if n > 0 {
		err = fmt.Errorf("%w: the answer carries more bytes than the range", common.ErrNotSupported)
	}
	b.end = err
	return err
}

func (b *exactBody) Close() error { return b.body.Close() }
