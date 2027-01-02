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
	"net"
	"os"
	"os/exec"
	"testing"

	"github.com/jeremyhahn/go-objstore/cmd/internal/servertest"
)

func TestMain(m *testing.M) { servertest.Main(m, main) }

// TestStop checks that the command closes its store after its transports have
// stopped and before it ends.
func TestStop(t *testing.T) {
	addr := servertest.FreeAddr(t)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-rest-host", host, "-rest-port", port,
		"-grpc=false", "-quic=false", "-mcp=false", "-unix=false")
	p := servertest.Start(t, cmd, addr)
	servertest.WaitOpen(t, addr)
	p.Terminate()
	p.CheckStopped(0)
}
