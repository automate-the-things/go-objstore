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

package lifecycle

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const maxRetentionSeconds = int64(math.MaxInt64 / time.Second)

func TestRetentionFromSeconds(t *testing.T) {
	for _, n := range []int64{0, -1, math.MinInt64, maxRetentionSeconds + 1, math.MaxInt64} {
		if d, err := RetentionFromSeconds(n); !errors.Is(err, common.ErrInvalidRetention) || !errors.Is(err, common.ErrInvalidArgument) || d != 0 {
			t.Errorf("RetentionFromSeconds(%d) = %v, %v, want ErrInvalidRetention", n, d, err)
		}
	}
	for n, want := range map[int64]time.Duration{
		1:                   time.Second,
		86400:               24 * time.Hour,
		maxRetentionSeconds: time.Duration(maxRetentionSeconds) * time.Second,
	} {
		if d, err := RetentionFromSeconds(n); err != nil || d != want {
			t.Errorf("RetentionFromSeconds(%d) = %v, %v, want %v", n, d, err, want)
		}
	}
}

func TestRetentionFromDays(t *testing.T) {
	const maxDays = int64(math.MaxInt64 / (24 * time.Hour))
	for _, n := range []int64{0, -1, math.MinInt64, maxDays + 1, math.MaxInt64} {
		if d, err := RetentionFromDays(n); !errors.Is(err, common.ErrInvalidRetention) || d != 0 {
			t.Errorf("RetentionFromDays(%d) = %v, %v, want ErrInvalidRetention", n, d, err)
		}
	}
	for n, want := range map[int64]time.Duration{
		1:       24 * time.Hour,
		30:      720 * time.Hour,
		maxDays: time.Duration(maxDays) * 24 * time.Hour,
	} {
		if d, err := RetentionFromDays(n); err != nil || d != want {
			t.Errorf("RetentionFromDays(%d) = %v, %v, want %v", n, d, err, want)
		}
	}
}
