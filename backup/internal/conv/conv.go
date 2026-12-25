// Package conv holds bounds-checked integer conversions for the on-disk
// formats: a length that does not fit its field is an error, never a
// silently truncated value.
package conv

import (
	"errors"
	"fmt"
	"math"
)

// ErrOverflow reports a value that does not fit the target integer type.
var ErrOverflow = errors.New("conv: value out of range")

// Uint32 returns n as a uint32, or ErrOverflow when n is negative or above
// math.MaxUint32.
func Uint32(n int) (uint32, error) {
	if n < 0 || uint64(n) > math.MaxUint32 {
		return 0, fmt.Errorf("%w: %d does not fit uint32", ErrOverflow, n)
	}
	return uint32(n), nil
}
