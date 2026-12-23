package conv

import (
	"errors"
	"math"
	"testing"
)

func TestUint32(t *testing.T) {
	for _, n := range []int{0, 1, 4096, math.MaxUint32} {
		got, err := Uint32(n)
		if err != nil || uint64(got) != uint64(n) {
			t.Fatalf("Uint32(%d) = %d, %v", n, got, err)
		}
	}
}

func TestUint32Overflow(t *testing.T) {
	cases := []int{-1, math.MinInt}
	if math.MaxInt > math.MaxUint32 {
		cases = append(cases, math.MaxUint32+1, math.MaxInt)
	}
	for _, n := range cases {
		if _, err := Uint32(n); !errors.Is(err, ErrOverflow) {
			t.Fatalf("Uint32(%d): got %v, want ErrOverflow", n, err)
		}
	}
}
