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
	"net/http"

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
	offset, length, err := r.Resolve(attrs.Size)
	if err != nil {
		return nil, err
	}
	body, err := obj.NewRangeReader(ctx, attrs.Generation, attrs.Metageneration, offset, length)
	if err != nil {
		return nil, err
	}
	return &common.RangeResult{
		Body:   body,
		Offset: offset,
		Length: length,
		Size:   attrs.Size,
		ETag:   attrs.Etag,
	}, nil
}
