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

package common

import (
	"context"
	"io"
)

// ConditionalPutter is an optional capability of a Storage: it creates an
// object only if its key has none. Find it with a type assertion. A backend
// that cannot decide this in one step at the storage does not implement it,
// and nothing emulates it with Exists followed by a put.
type ConditionalPutter interface {
	// PutIfAbsent stores data and metadata under key if, at the step that
	// publishes the object, no object has the key. The guarantee holds against
	// every writer of the storage, also in other processes. metadata may be nil.
	//
	//   - The key has an object: the error wraps ErrAlreadyExists, and the
	//     object and its metadata are unchanged. data may have been read in
	//     part or not at all.
	//   - The storage cannot decide it atomically: the error wraps
	//     ErrNotSupported and nothing is published.
	//   - data fails or ctx is cancelled: that error is returned and nothing is
	//     published.
	PutIfAbsent(ctx context.Context, key string, data io.Reader, metadata *Metadata) error
}
