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

package rest

import (
	"net/http"
	"testing"
)

// TestCheckIntervalLimit adds a policy with the highest interval, which is stored
// as it is, and one with a second more, which is refused.
func TestCheckIntervalLimit(t *testing.T) {
	const highest = 9_223_372_036
	for _, seconds := range []int64{highest, highest + 1, 10_000_000_000} {
		storage := NewMockStorageWithReplication()
		w := serve(t, storage, http.MethodPost, "/replication/policies", map[string]any{
			"id": "p", "source_backend": "local", "destination_backend": "s3", "check_interval_seconds": seconds,
		})
		policy, stored := storage.replicationMgr.policies["p"]
		if seconds > highest {
			if w.Code != http.StatusBadRequest || stored {
				t.Errorf("%d: %d %s, stored %v, want 400", seconds, w.Code, w.Body, stored)
			}
			continue
		}
		if w.Code != http.StatusCreated || int64(policy.CheckInterval.Seconds()) != seconds {
			t.Errorf("%d: %d %s, stored %v", seconds, w.Code, w.Body, policy.CheckInterval)
		}
	}
}
