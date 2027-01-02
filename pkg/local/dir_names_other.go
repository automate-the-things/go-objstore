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

//go:build !linux

package local

import "os"

// nameOfDirectory identifies no directory on this platform, so each write flushes the
// names of its directories.
func nameOfDirectory(*os.Root, string) (directoryName, bool) {
	return directoryName{}, false
}
