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
	"errors"
	"math"
	"testing"
)

func TestByteRangeResolve(t *testing.T) {
	tests := []struct {
		name       string
		r          ByteRange
		size       int64
		wantOffset int64
		wantLength int64
		wantErr    error
	}{
		{"zero value is the whole object", ByteRange{}, 10, 0, 10, nil},
		{"first byte", ByteRange{Length: 1}, 10, 0, 1, nil},
		{"last byte by offset", ByteRange{Offset: 9, Length: 1}, 10, 9, 1, nil},
		{"last byte by suffix", ByteRange{Length: 1, Suffix: true}, 10, 9, 1, nil},
		{"inside", ByteRange{Offset: 3, Length: 4}, 10, 3, 4, nil},
		{"open end", ByteRange{Offset: 3}, 10, 3, 7, nil},
		{"end at the size", ByteRange{Offset: 3, Length: 7}, 10, 3, 7, nil},
		{"end past the size", ByteRange{Offset: 3, Length: 8}, 10, 3, 7, nil},
		{"suffix", ByteRange{Length: 4, Suffix: true}, 10, 6, 4, nil},
		{"suffix of the size", ByteRange{Length: 10, Suffix: true}, 10, 0, 10, nil},
		{"suffix longer than the object", ByteRange{Length: 11, Suffix: true}, 10, 0, 10, nil},

		{"largest length", ByteRange{Offset: 3, Length: math.MaxInt64}, 10, 3, 7, nil},
		{"largest suffix", ByteRange{Length: math.MaxInt64, Suffix: true}, 10, 0, 10, nil},
		{"largest offset", ByteRange{Offset: math.MaxInt64}, 10, 0, 0, ErrRangeNotSatisfiable},
		{"largest offset and length", ByteRange{Offset: math.MaxInt64, Length: math.MaxInt64}, 10, 0, 0, ErrRangeNotSatisfiable},
		{
			"end past the largest int64",
			ByteRange{Offset: math.MaxInt64 - 1, Length: math.MaxInt64}, math.MaxInt64,
			math.MaxInt64 - 1, 1, nil,
		},

		{"offset at the size", ByteRange{Offset: 10}, 10, 0, 0, ErrRangeNotSatisfiable},
		{"offset past the size", ByteRange{Offset: 11, Length: 1}, 10, 0, 0, ErrRangeNotSatisfiable},
		{"zero value of an empty object", ByteRange{}, 0, 0, 0, ErrRangeNotSatisfiable},
		{"length of an empty object", ByteRange{Length: 1}, 0, 0, 0, ErrRangeNotSatisfiable},
		{"suffix of an empty object", ByteRange{Length: 1, Suffix: true}, 0, 0, 0, ErrRangeNotSatisfiable},

		{"negative offset", ByteRange{Offset: -1}, 10, 0, 0, ErrInvalidArgument},
		{"negative length", ByteRange{Length: -1}, 10, 0, 0, ErrInvalidArgument},
		{"smallest offset", ByteRange{Offset: math.MinInt64}, 10, 0, 0, ErrInvalidArgument},
		{"suffix with an offset", ByteRange{Offset: 1, Length: 1, Suffix: true}, 10, 0, 0, ErrInvalidArgument},
		{"suffix without a length", ByteRange{Suffix: true}, 10, 0, 0, ErrInvalidArgument},
		{"negative suffix", ByteRange{Length: -1, Suffix: true}, 10, 0, 0, ErrInvalidArgument},
		{"invalid range of an empty object", ByteRange{Length: -1}, 0, 0, 0, ErrInvalidArgument},
		{"invalid range past the size", ByteRange{Offset: 11, Length: -1}, 10, 0, 0, ErrInvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			offset, length, err := tt.r.Resolve(tt.size)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if offset != tt.wantOffset || length != tt.wantLength {
				t.Errorf("got offset %d length %d, want offset %d length %d", offset, length, tt.wantOffset, tt.wantLength)
			}
			if errors.Is(tt.wantErr, ErrRangeNotSatisfiable) {
				var unsatisfiable *RangeNotSatisfiableError
				if !errors.As(err, &unsatisfiable) {
					t.Fatalf("err is %T, want *RangeNotSatisfiableError", err)
				}
				if unsatisfiable.Size != tt.size {
					t.Errorf("Size = %d, want %d", unsatisfiable.Size, tt.size)
				}
			}
		})
	}
}

// rangeStorage is a storage that offers ranged reads and records them.
type rangeStorage struct {
	*mockUnderlyingStorage
	result *RangeResult
	keys   []string
	ranges []ByteRange
}

func (s *rangeStorage) GetRange(_ context.Context, key string, r ByteRange) (*RangeResult, error) {
	s.keys = append(s.keys, key)
	s.ranges = append(s.ranges, r)
	return s.result, nil
}

func TestReadRange_NotSupported(t *testing.T) {
	res, err := ReadRange(context.Background(), newMockUnderlyingStorage(), "k", ByteRange{})
	if !errors.Is(err, ErrNotSupported) {
		t.Errorf("err = %v, want ErrNotSupported", err)
	}
	if res != nil {
		t.Errorf("result = %+v, want nil", res)
	}
}

func TestReadRange_Forwards(t *testing.T) {
	s := &rangeStorage{mockUnderlyingStorage: newMockUnderlyingStorage(), result: &RangeResult{Size: 9}}
	r := ByteRange{Offset: 2, Length: 3}

	res, err := ReadRange(context.Background(), s, "k", r)
	if err != nil {
		t.Fatal(err)
	}
	if res != s.result {
		t.Errorf("result = %+v, want the one of the storage", res)
	}
	if len(s.keys) != 1 || s.keys[0] != "k" || s.ranges[0] != r {
		t.Errorf("calls = %v %v", s.keys, s.ranges)
	}
}
