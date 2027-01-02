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

package objstore

import (
	"context"
	"fmt"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/validation"
)

// GetRange reads a byte range of the object the key reference names. The
// reference selects the backend as it does for Get, and the caller closes the
// body of the result. It returns common.ErrNotSupported when the backend does
// not offer ranged reads, or refuses them for this object as an encrypted
// backend does.
func GetRange(ctx context.Context, keyRef string, r common.ByteRange) (*common.RangeResult, error) {
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return nil, fmt.Errorf("invalid key reference: %w", err)
	}
	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return nil, err
	}
	return common.ReadRange(ctx, storage, key, r)
}
