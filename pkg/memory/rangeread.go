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

package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// Memory implements common.RangeReader.
var _ common.RangeReader = (*Memory)(nil)

// GetRange implements common.RangeReader. The bytes and the metadata are
// taken under one hold of the lock, and only the range is copied.
func (m *Memory) GetRange(ctx context.Context, key string, r common.ByteRange) (*common.RangeResult, error) {
	if err := m.validateKey(key); err != nil {
		return nil, err
	}
	// Resolve refuses an invalid range whatever the size, so it is checked
	// here before the object is looked up.
	if _, _, err := r.Resolve(0); errors.Is(err, common.ErrInvalidArgument) {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	obj, exists := m.objects[key]
	if !exists {
		return nil, fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	size := int64(len(obj.data))
	offset, length, err := r.Resolve(size)
	if err != nil {
		return nil, err
	}
	return &common.RangeResult{
		Body:   io.NopCloser(bytes.NewReader(bytes.Clone(obj.data[offset : offset+length]))),
		Offset: offset,
		Length: length,
		Size:   size,
		ETag:   obj.metadata.ETag,
	}, nil
}
