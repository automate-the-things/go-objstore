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

package storagetest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	rangeKey = "range/object.bin"

	// rangeMark is the smallest part size of a multipart store, where a
	// stored object can have a seam.
	rangeMark = 5 << 20
	// rangeLargeSize is the size of the large object: 8 MiB and a few bytes.
	rangeLargeSize = 8<<20 + 5
)

// RunRangeRead is the conformance suite of common.RangeReader. newStore
// returns a store that offers the capability and does not hold the keys the
// suite writes, which start with "range/".
func RunRangeRead(t *testing.T, newStore func(t *testing.T) common.Storage) {
	t.Run("Ranges", func(t *testing.T) { rangeReadServed(t, newStore(t)) })
	t.Run("LargeObject", func(t *testing.T) { rangeReadLarge(t, newStore(t)) })
	t.Run("NotSatisfiable", func(t *testing.T) { rangeReadNotSatisfiable(t, newStore(t)) })
	t.Run("Invalid", func(t *testing.T) { rangeReadInvalid(t, newStore(t)) })
	t.Run("MissingKey", func(t *testing.T) { rangeReadMissingKey(t, newStore(t)) })
	t.Run("CancelledContext", func(t *testing.T) { rangeReadCancelled(t, newStore(t)) })
	t.Run("Overwrite", func(t *testing.T) { rangeReadOverwrite(t, newStore(t)) })
}

// rangePayload returns n bytes that depend on seed. The period is a prime, so
// a range served from a wrong offset differs.
func rangePayload(seed byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i%251)
	}
	return b
}

func rangePut(t *testing.T, s common.Storage, data []byte) {
	t.Helper()
	if err := s.PutWithContext(context.Background(), rangeKey, bytes.NewReader(data)); err != nil {
		t.Fatalf("Put: %v", err)
	}
}

// rangeOpen opens r and checks that the result describes want, the bytes of
// object from offset on.
func rangeOpen(t *testing.T, s common.Storage, r common.ByteRange, object []byte, offset, length int64) *common.RangeResult {
	t.Helper()
	res, err := common.ReadRange(context.Background(), s, rangeKey, r)
	if err != nil {
		t.Fatalf("GetRange %+v: %v", r, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.Offset != offset || res.Length != length || res.Size != int64(len(object)) {
		t.Errorf("GetRange %+v = offset %d length %d size %d, want offset %d length %d size %d",
			r, res.Offset, res.Length, res.Size, offset, length, len(object))
	}
	md, err := s.GetMetadata(context.Background(), rangeKey)
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if md.ETag != "" && res.ETag != md.ETag {
		t.Errorf("GetRange %+v: ETag = %q, GetMetadata has %q", r, res.ETag, md.ETag)
	}
	return res
}

// rangeCheck opens r, reads it to its end and compares it byte for byte.
func rangeCheck(t *testing.T, s common.Storage, r common.ByteRange, object []byte, offset, length int64) {
	t.Helper()
	res := rangeOpen(t, s, r, object, offset, length)
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read %+v: %v", r, err)
	}
	if !bytes.Equal(got, object[offset:offset+length]) {
		t.Errorf("GetRange %+v: %d bytes that are not bytes %d to %d of the object", r, len(got), offset, offset+length-1)
	}
	if err := res.Body.Close(); err != nil {
		t.Errorf("close %+v: %v", r, err)
	}
}

func rangeReadServed(t *testing.T, s common.Storage) {
	object := rangePayload(1, 1000)
	rangePut(t, s, object)

	tests := []struct {
		name           string
		r              common.ByteRange
		offset, length int64
	}{
		{"first byte", common.ByteRange{Length: 1}, 0, 1},
		{"last byte by offset", common.ByteRange{Offset: 999, Length: 1}, 999, 1},
		{"last byte by suffix", common.ByteRange{Length: 1, Suffix: true}, 999, 1},
		{"inside", common.ByteRange{Offset: 100, Length: 300}, 100, 300},
		{"open end", common.ByteRange{Offset: 400}, 400, 600},
		{"suffix", common.ByteRange{Length: 10, Suffix: true}, 990, 10},
		{"suffix longer than the object", common.ByteRange{Length: 1001, Suffix: true}, 0, 1000},
		{"end past the size", common.ByteRange{Offset: 990, Length: 11}, 990, 10},
		{"zero value", common.ByteRange{}, 0, 1000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rangeCheck(t, s, tt.r, object, tt.offset, tt.length)
		})
	}
}

func rangeReadLarge(t *testing.T, s common.Storage) {
	object := rangePayload(2, rangeLargeSize)
	rangePut(t, s, object)
	rangeCheck(t, s, common.ByteRange{Offset: rangeMark - 1000, Length: 3000}, object, rangeMark-1000, 3000)
	rangeCheck(t, s, common.ByteRange{Offset: 1 << 20}, object, 1<<20, rangeLargeSize-1<<20)
}

func rangeReadNotSatisfiable(t *testing.T, s common.Storage) {
	tests := []struct {
		name string
		size int
		r    common.ByteRange
	}{
		{"offset at the size", 10, common.ByteRange{Offset: 10, Length: 1}},
		{"offset past the size", 10, common.ByteRange{Offset: 11, Length: 1}},
		{"open end at the size", 10, common.ByteRange{Offset: 10}},
		{"length of an empty object", 0, common.ByteRange{Length: 1}},
		{"open end of an empty object", 0, common.ByteRange{}},
		{"suffix of an empty object", 0, common.ByteRange{Length: 1, Suffix: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rangePut(t, s, rangePayload(3, tt.size))
			err := rangeRefused(t, context.Background(), s, rangeKey, tt.r)
			if !errors.Is(err, common.ErrRangeNotSatisfiable) {
				t.Errorf("err = %v, want ErrRangeNotSatisfiable", err)
			}
			var unsatisfiable *common.RangeNotSatisfiableError
			if !errors.As(err, &unsatisfiable) {
				t.Fatalf("err is %T, want *RangeNotSatisfiableError", err)
			}
			if unsatisfiable.Size != int64(tt.size) {
				t.Errorf("Size = %d, want %d", unsatisfiable.Size, tt.size)
			}
		})
	}
}

func rangeReadInvalid(t *testing.T, s common.Storage) {
	rangePut(t, s, rangePayload(4, 10))
	tests := []struct {
		name string
		r    common.ByteRange
	}{
		{"negative offset", common.ByteRange{Offset: -1}},
		{"negative length", common.ByteRange{Length: -1}},
		{"suffix with an offset", common.ByteRange{Offset: 1, Length: 1, Suffix: true}},
		{"suffix without a length", common.ByteRange{Suffix: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The range is refused before the object is looked up, so a
			// missing key gives the same answer.
			for _, key := range []string{rangeKey, "range/missing.bin"} {
				if err := rangeRefused(t, context.Background(), s, key, tt.r); !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("%s: err = %v, want ErrInvalidArgument", key, err)
				}
			}
		})
	}
}

func rangeReadMissingKey(t *testing.T, s common.Storage) {
	if err := rangeRefused(t, context.Background(), s, "range/missing.bin", common.ByteRange{}); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("missing key: err = %v, want ErrKeyNotFound", err)
	}
	if err := rangeRefused(t, context.Background(), s, "../escape", common.ByteRange{}); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("invalid key: err = %v, want ErrInvalidArgument", err)
	}
}

func rangeReadCancelled(t *testing.T, s common.Storage) {
	rangePut(t, s, rangePayload(5, 10))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rangeRefused(t, ctx, s, rangeKey, common.ByteRange{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// rangeRefused returns the error of a ranged read that must not give a result.
func rangeRefused(t *testing.T, ctx context.Context, s common.Storage, key string, r common.ByteRange) error {
	t.Helper()
	res, err := common.ReadRange(ctx, s, key, r)
	if err == nil {
		_ = res.Body.Close()
		t.Fatalf("GetRange %q %+v succeeded", key, r)
	}
	if res != nil {
		t.Errorf("GetRange %q %+v returned a result with the error %v", key, r, err)
	}
	return err
}

// rangeReadOverwrite replaces the object while a range of it is being read.
func rangeReadOverwrite(t *testing.T, s common.Storage) {
	first := rangePayload(6, rangeLargeSize)
	second := rangePayload(99, rangeLargeSize/2)
	rangePut(t, s, first)

	r := common.ByteRange{Offset: 1}
	open := rangeOpen(t, s, r, first, 1, rangeLargeSize-1)
	head := make([]byte, 100)
	if _, err := io.ReadFull(open.Body, head); err != nil {
		t.Fatalf("read before the overwrite: %v", err)
	}

	rangePut(t, s, second)

	tail, err := io.ReadAll(open.Body)
	got := append(head, tail...)
	switch {
	case !bytes.HasPrefix(first[1:], got):
		t.Errorf("the open body gave %d bytes that are not all of the first revision", len(got))
	case err == nil && len(got) != len(first)-1:
		t.Errorf("the open body ended without an error after %d of %d bytes", len(got), len(first)-1)
	}

	next := rangeOpen(t, s, r, second, 1, int64(len(second)-1))
	if next.ETag == open.ETag {
		t.Errorf("both revisions have the ETag %q", next.ETag)
	}
	rangeCheck(t, s, r, second, 1, int64(len(second)-1))
}
