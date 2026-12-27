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

// Package lifecycle converts the retention of a lifecycle policy, as a
// transport or a provider states it, to a duration.
package lifecycle

import (
	"math"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// RetentionFromSeconds converts a retention in seconds to a duration. It returns
// common.ErrInvalidRetention for a value that is zero, negative or too large
// for a time.Duration.
func RetentionFromSeconds(seconds int64) (time.Duration, error) {
	return retentionFrom(seconds, time.Second)
}

// RetentionFromDays is RetentionFromSeconds for a retention in days.
func RetentionFromDays(days int64) (time.Duration, error) {
	return retentionFrom(days, 24*time.Hour)
}

func retentionFrom(n int64, unit time.Duration) (time.Duration, error) {
	if n <= 0 || n > math.MaxInt64/int64(unit) {
		return 0, common.ErrInvalidRetention
	}
	return time.Duration(n) * unit, nil
}
