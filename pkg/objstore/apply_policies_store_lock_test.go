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

package objstore

import (
	"runtime"
	"testing"
)

// hasStoreLock reports whether a local store has the store lock on this
// platform, without which a pass removes nothing. It names the platforms rather
// than asks the store, so a lock that is lost on one of them fails the tests.
func hasStoreLock() bool {
	switch runtime.GOOS {
	case "darwin", "dragonfly", "freebsd", "linux", "netbsd", "openbsd":
		return true
	}
	return false
}

// needsStoreLock skips a test whose pass removes objects of a local store, on a
// platform where it removes none. TestApplyPolicies_WithoutStoreLock holds there.
func needsStoreLock(t *testing.T) {
	t.Helper()
	if !hasStoreLock() {
		t.Skip("the local backend has no store lock on this platform")
	}
}
