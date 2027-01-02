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
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/jeremyhahn/go-objstore/cmd/internal/servertest"
)

func TestMain(m *testing.M) {
	stopWait = 500 * time.Millisecond
	servertest.Main(m, main)
}

// TestStop checks that the command closes its store after its transport has
// stopped and before it ends.
func TestStop(t *testing.T) {
	addr := servertest.FreeAddr(t)
	p := servertest.Start(t, exec.Command(os.Args[0], "-addr", addr), addr)
	servertest.WaitOpen(t, addr)
	p.Terminate()
	p.CheckStopped(0)
}

// TestStop_OpenCall checks that the command closes its store and ends while a
// client keeps a call open.
func TestStop_OpenCall(t *testing.T) {
	addr := servertest.FreeAddr(t)
	p := servertest.Start(t, exec.Command(os.Args[0], "-addr", addr), addr)
	servertest.WaitOpen(t, addr)

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	watch, err := grpc_health_v1.NewHealthClient(conn).Watch(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Recv(); err != nil {
		t.Fatal(err)
	}

	p.Terminate()
	p.CheckStopped(0)
}
