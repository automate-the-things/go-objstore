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

package mcp

import (
	"errors"
	"testing"
)

// TestCheckIntervalLimit adds a policy with the highest interval, which is stored
// as it is, and one with a second more, which is refused.
func TestCheckIntervalLimit(t *testing.T) {
	const highest = 9_223_372_036
	for _, seconds := range []int64{highest, highest + 1, 10_000_000_000} {
		storage := NewMockStorageWithReplication()
		_, err := createTestToolExecutor(t, storage).Execute(t.Context(), "objstore_add_replication_policy", map[string]any{
			"id": "p", "source_backend": "local", "destination_backend": "s3", "check_interval": float64(seconds),
		})
		policy, stored := storage.repMgr.policies["p"]
		if seconds > highest {
			if !errors.Is(err, ErrInvalidParameter) || stored {
				t.Errorf("%d: %v, stored %v, want %v", seconds, err, stored, ErrInvalidParameter)
			}
			continue
		}
		if err != nil || int64(policy.CheckInterval.Seconds()) != seconds {
			t.Errorf("%d: %v, stored %v", seconds, err, policy.CheckInterval)
		}
	}
}
