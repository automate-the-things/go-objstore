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
	"fmt"
	"io"
)

// RangeReader reads a byte range of an object.
//
// It is an optional capability. Callers reach it through ReadRange, which
// detects it with a type assertion; Storage is not widened.
type RangeReader interface {
	// GetRange returns the bytes of r. The body, Size and ETag of the result
	// are of one revision of the object, also when the object is overwritten
	// or deleted while the body is read: the body may then fail, but it never
	// mixes two revisions. Two calls are not tied together; a caller that
	// reads an object in several ranges compares ETag between the results.
	// That comparison has a limit: on the local and memory backends the ETag
	// is built from whole seconds and the size, so two writes of the same size
	// within one second share an ETag and are not told apart.
	//
	// An invalid range is ErrInvalidArgument, a range that holds no byte of
	// the object is a *RangeNotSatisfiableError, and a missing key is
	// ErrKeyNotFound. ErrNotSupported means that this object cannot be read
	// by range; a caller treats it as a storage without the capability.
	GetRange(ctx context.Context, key string, r ByteRange) (*RangeResult, error)
}

// ByteRange selects bytes of an object in one of three shapes: an offset and
// a length, an offset with an open end (Length 0), or a suffix. The zero value
// is the whole object.
type ByteRange struct {
	Offset int64 // first byte, counted from 0
	Length int64 // number of bytes; 0 reads to the end of the object
	Suffix bool  // the last Length bytes; Offset must be 0
}

// Resolve returns the first byte and the number of bytes r selects in an
// object of the given size. An end past the size is cut to the size, and a
// suffix longer than the object is the whole object.
//
// A negative Offset or Length, and a suffix with an Offset or without a
// Length, is ErrInvalidArgument whatever the size. An Offset at or past the
// size, and any range of an empty object, is a *RangeNotSatisfiableError.
func (r ByteRange) Resolve(size int64) (offset, length int64, err error) {
	switch {
	case r.Offset < 0:
		return 0, 0, fmt.Errorf("%w: negative range offset", ErrInvalidArgument)
	case r.Length < 0:
		return 0, 0, fmt.Errorf("%w: negative range length", ErrInvalidArgument)
	case r.Suffix && r.Offset != 0:
		return 0, 0, fmt.Errorf("%w: suffix range with an offset", ErrInvalidArgument)
	case r.Suffix && r.Length == 0:
		return 0, 0, fmt.Errorf("%w: suffix range without a length", ErrInvalidArgument)
	case r.Offset >= size:
		return 0, 0, &RangeNotSatisfiableError{Size: size}
	case r.Suffix:
		length = min(r.Length, size)
		return size - length, length, nil
	}

	// The bytes left are compared, not the end of the range: Offset+Length
	// can pass the largest int64.
	length = size - r.Offset
	if r.Length > 0 {
		length = min(r.Length, length)
	}
	return r.Offset, length, nil
}

// RangeResult is the answer to one ranged read. Offset, Length and Size
// describe the bytes served, after the range was cut to the object.
type RangeResult struct {
	Body   io.ReadCloser // yields exactly Length bytes; the caller closes it
	Offset int64         // first byte served
	Length int64         // bytes served
	Size   int64         // total size of the object
	ETag   string        // of the revision the bytes are from
}

// RangeNotSatisfiableError reports a range that holds no byte of the object.
// It unwraps to ErrRangeNotSatisfiable.
type RangeNotSatisfiableError struct {
	Size int64 // total size of the object
}

// Error returns the message of ErrRangeNotSatisfiable with the object size.
func (e *RangeNotSatisfiableError) Error() string {
	return fmt.Sprintf("%v: object size %d", ErrRangeNotSatisfiable, e.Size)
}

// Unwrap returns ErrRangeNotSatisfiable.
func (e *RangeNotSatisfiableError) Unwrap() error {
	return ErrRangeNotSatisfiable
}

// ReadRange reads a range of an object from s, or returns ErrNotSupported when
// s is not a RangeReader. A wrapper that forwards ranged reads calls it too.
func ReadRange(ctx context.Context, s Storage, key string, r ByteRange) (*RangeResult, error) {
	rr, ok := s.(RangeReader)
	if !ok {
		return nil, ErrNotSupported
	}
	return rr.GetRange(ctx, key, r)
}
