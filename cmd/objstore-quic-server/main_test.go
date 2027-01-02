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
	"os"
	"os/exec"
	"testing"

	"github.com/jeremyhahn/go-objstore/cmd/internal/servertest"
)

func TestMain(m *testing.M) { servertest.Main(m, main) }

// TestStop checks that the command closes its store after its transport has
// stopped and before it ends.
func TestStop(t *testing.T) {
	p := servertest.Start(t, exec.Command(os.Args[0], "-addr", "127.0.0.1:0", "-selfsigned"), "")
	p.WaitFor("server listening")
	p.Terminate()
	p.CheckStopped(0)
}

// TestStop_NoCertificate checks that a command that cannot start its transport
// closes its store too.
func TestStop_NoCertificate(t *testing.T) {
	p := servertest.Start(t, exec.Command(os.Args[0], "-addr", "127.0.0.1:0"), "")
	p.CheckStopped(1)
}
