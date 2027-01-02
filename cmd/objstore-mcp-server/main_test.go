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

// TestStop checks that the command closes its store after its transport has
// stopped and before it ends.
func TestStop(t *testing.T) {
	addr := servertest.FreeAddr(t)
	p := servertest.Start(t, exec.Command(os.Args[0], "-mode", "http", "-addr", addr), addr)
	servertest.WaitOpen(t, addr)
	p.Terminate()
	p.CheckStopped(0)
}

// TestStop_Stdio checks that the command also stops while the client keeps
// stdin open.
func TestStop_Stdio(t *testing.T) {
	p := servertest.Start(t, exec.Command(os.Args[0], "-mode", "stdio"), "")
	p.WaitFor("Starting MCP server")
	p.Terminate()
	p.CheckStopped(0)
}

// TestStop_AddressInUse checks that a command whose transport fails closes its
// store too.
func TestStop_AddressInUse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	p := servertest.Start(t, exec.Command(os.Args[0], "-mode", "http", "-addr", listener.Addr().String()), "")
	p.CheckStopped(1)
}
