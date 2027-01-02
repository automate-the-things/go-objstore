package conv

import (
	"errors"
	"math"
	"strconv"
	"testing"
)

// maxUint32 is a typed variable, not a constant: int(maxUint32) then compiles
// on a 32-bit target, where the value does not fit an int. Convert it only
// behind a check of strconv.IntSize.
var maxUint32 uint64 = math.MaxUint32

func TestUint32(t *testing.T) {
	cases := []int{0, 1, 4096, math.MaxInt32}
	if strconv.IntSize == 32 {
		cases = append(cases, math.MaxInt)
	} else {
		cases = append(cases, int(maxUint32))
	}
	for _, n := range cases {
		got, err := Uint32(n)
		if err != nil || uint64(got) != uint64(n) {
			t.Fatalf("Uint32(%d) = %d, %v", n, got, err)
		}
	}
}

func TestUint32Overflow(t *testing.T) {
	cases := []int{-1, math.MinInt}
	if strconv.IntSize > 32 {
		cases = append(cases, int(maxUint32+1), math.MaxInt)
	}
	for _, n := range cases {
		if _, err := Uint32(n); !errors.Is(err, ErrOverflow) {
			t.Fatalf("Uint32(%d): got %v, want ErrOverflow", n, err)
		}
	}
}
