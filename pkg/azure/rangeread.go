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

//go:build azureblob

package azure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Azure/azure-storage-blob-go/azblob"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// Azure implements common.RangeReader.
var _ common.RangeReader = (*Azure)(nil)

// rangeAPI is implemented by a blob that serves ranged reads. It is kept apart
// from BlobAPI so that a blob without it still serves whole objects.
type rangeAPI interface {
	// NewRangeReader reads count bytes from offset on of a blob of size
	// bytes, on the condition that the blob still has the ETag ifMatch. When
	// it has not, the error carries the service code ConditionNotMet.
	NewRangeReader(ctx context.Context, offset, count, size int64, ifMatch string) (io.ReadCloser, error)
}

// The blob of the SDK client serves ranged reads.
var _ rangeAPI = blobWrapper{}

// rangeRestarts is how often GetRange starts again when the blob changes
// between the read of its properties and the read of its bytes.
const rangeRestarts = 3

// errGzipRange refuses a ranged read of a blob with the content encoding gzip.
var errGzipRange = fmt.Errorf("%w: ranged read of a gzip-encoded blob", common.ErrNotSupported)

// GetRange implements common.RangeReader. The size and the ETag come from the
// blob's properties, and the bytes are read on the condition that the blob
// still has that ETag. When it has not, the call starts again from the
// properties, at most rangeRestarts times; after that the error wraps
// common.ErrUnavailable.
//
// A blob with gzip among its content encodings is refused with an error
// wrapping common.ErrNotSupported: most HTTP clients decompress it, and a part
// of it cannot be decompressed. So is a blob whose properties name no size or
// no ETag, and an answer that is not the range asked for or has another ETag.
func (a *Azure) GetRange(ctx context.Context, key string, r common.ByteRange) (*common.RangeResult, error) {
	if err := a.requireContainer(); err != nil {
		return nil, err
	}
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	// Resolve refuses an invalid range whatever the size, so it is checked
	// here before the blob is looked up.
	if _, _, err := r.Resolve(0); errors.Is(err, common.ErrInvalidArgument) {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	blob := a.container.NewBlockBlob(key)
	for restarts := 0; ; restarts++ {
		res, err := readRange(ctx, blob, r)
		if err == nil {
			return res, nil
		}
		if !hasServiceCode(err, azblob.ServiceCodeConditionNotMet) {
			return nil, mapNotFound(err, key)
		}
		if restarts == rangeRestarts {
			return nil, fmt.Errorf("%w: %s keeps changing: %w", common.ErrUnavailable, key, err)
		}
	}
}

// readRange makes one attempt at a ranged read. The error carries the service
// code ConditionNotMet when the blob changed after its properties were read.
func readRange(ctx context.Context, blob BlobAPI, r common.ByteRange) (*common.RangeResult, error) {
	ranges, ok := blob.(rangeAPI)
	if !ok {
		return nil, fmt.Errorf("%w: the azure blob cannot be read by range", common.ErrNotSupported)
	}
	props, err := blob.GetProperties(ctx)
	if err != nil {
		return nil, err
	}
	// An HTTP client that does not decompress would hand on a part of the
	// gzip stream, so the answer does not depend on the client.
	if hasGzip(props.ContentEncoding) {
		return nil, errGzipRange
	}
	// The SDK gives a negative size when the answer names none.
	if props.Size < 0 {
		return nil, fmt.Errorf("%w: the blob's properties name no size", common.ErrNotSupported)
	}
	// The SDK sends no condition for an empty ETag, so the bytes could be of
	// another revision than the size.
	if strings.Trim(props.ETag, `"`) == "" {
		return nil, fmt.Errorf("%w: the blob's properties name no ETag", common.ErrNotSupported)
	}
	offset, length, err := r.Resolve(props.Size)
	if err != nil {
		return nil, err
	}
	body, err := ranges.NewRangeReader(ctx, offset, length, props.Size, props.ETag)
	if err != nil {
		return nil, err
	}
	return &common.RangeResult{
		Body:   &exactBody{body: body, left: length},
		Offset: offset,
		Length: length,
		Size:   props.Size,
		ETag:   props.ETag,
	}, nil
}

// hasGzip reports whether gzip is in the list of content encodings.
func hasGzip(contentEncoding string) bool {
	for encoding := range strings.SplitSeq(contentEncoding, ",") {
		if strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
			return true
		}
	}
	return false
}

// contentEncodings returns the content encodings of an answer as one list, also
// when it names them in more than one header field.
func contentEncodings(resp *http.Response) string {
	return strings.Join(resp.Header.Values("Content-Encoding"), ", ")
}

// checkRangeAnswer returns an error wrapping common.ErrNotSupported unless the
// answer carries the count stored bytes from offset on of a blob of size bytes
// with the ETag etag.
func checkRangeAnswer(resp *http.Response, offset, count, size int64, etag string) error {
	// The HTTP client decompresses an answer with the content encoding gzip,
	// also where the blob's properties do not name it. The range counts the
	// stored bytes.
	if resp.Uncompressed || hasGzip(contentEncodings(resp)) {
		return errGzipRange
	}
	got := resp.Header.Get("Content-Range")
	want := fmt.Sprintf("bytes %d-%d/%d", offset, offset+count-1, size)
	// The length is negative when the answer names none.
	if resp.StatusCode != http.StatusPartialContent || !strings.EqualFold(got, want) ||
		(resp.ContentLength >= 0 && resp.ContentLength != count) {
		return fmt.Errorf("%w: the endpoint answers the range %q with status %d, Content-Range %q and length %d",
			common.ErrNotSupported, want, resp.StatusCode, got, resp.ContentLength)
	}
	// An endpoint that ignores If-Match can answer with another revision.
	if got := resp.Header.Get("ETag"); got != etag {
		return fmt.Errorf("%w: the endpoint answers a range of the blob with the ETag %s with the ETag %q",
			common.ErrNotSupported, etag, got)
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
