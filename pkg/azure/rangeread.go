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
	"strings"

	"github.com/Azure/azure-storage-blob-go/azblob"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// Azure implements common.RangeReader.
var _ common.RangeReader = (*Azure)(nil)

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
// A blob with the content encoding gzip is refused with an error wrapping
// common.ErrNotSupported: most HTTP clients decompress it, and a part of it
// cannot be decompressed.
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
	props, err := blob.GetProperties(ctx)
	if err != nil {
		return nil, err
	}
	// An HTTP client that does not decompress would hand on a part of the
	// gzip stream, so the answer does not depend on the client.
	if strings.EqualFold(props.ContentEncoding, "gzip") {
		return nil, errGzipRange
	}
	offset, length, err := r.Resolve(props.Size)
	if err != nil {
		return nil, err
	}
	body, err := blob.NewRangeReader(ctx, offset, length, props.ETag)
	if err != nil {
		return nil, err
	}
	return &common.RangeResult{
		Body:   body,
		Offset: offset,
		Length: length,
		Size:   props.Size,
		ETag:   props.ETag,
	}, nil
}
