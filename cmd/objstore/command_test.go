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

package main

import (
	"flag"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/surface"
)

var update = flag.Bool("update", false, "write the command baseline instead of comparing with it")

// TestCommandSurface compares the command tree with its committed baseline.
func TestCommandSurface(t *testing.T) {
	guard := surface.LineGuard("objstore command", surface.CommandFile, surface.Commands(rootCmd))
	if err := guard.Run("../..", *update); err != nil {
		t.Error(err)
	}
}
