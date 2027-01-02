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

package local

import "testing"

func TestPutIfAbsentSupportedSystems(t *testing.T) {
	for system, want := range map[string]bool{
		"linux":   true,
		"darwin":  false,
		"windows": false,
		"unknown": false,
		"":        false,
	} {
		if got := createOnlyOn(system); got != want {
			t.Errorf("createOnlyOn(%q) = %v, want %v", system, got, want)
		}
	}
}
