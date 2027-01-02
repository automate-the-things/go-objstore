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
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jeremyhahn/go-objstore/cmd/internal/shutdown"
	"github.com/jeremyhahn/go-objstore/internal/serverconfig"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	mcpserver "github.com/jeremyhahn/go-objstore/pkg/server/mcp"
)

// How long the server may take to stop after the signal. In stdio mode it stops
// only when the client closes stdin, so that wait is short.
const (
	httpStopWait  = 30 * time.Second
	stdioStopWait = 5 * time.Second
)

func main() {
	os.Exit(run(os.Args[0], os.Args[1:]))
}

// run opens the storage, serves it until the command is told to stop, and closes
// it. It returns the exit code.
func run(name string, args []string) int {
	cfg, err := serverconfig.Load(name, args, serverconfig.Defaults(), serverconfig.BindMCPServerFlags)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		slog.Error("Invalid configuration", "error", err)
		return 2
	}

	// The local backend also gets the lifecycle settings; other backends
	// ignore the lifecycle section.
	if cfg.Backend != "local" {
		slog.Info("Lifecycle settings ignored: they apply to the local backend only", "backend", cfg.Backend)
	} else if cfg.Lifecycle.Run {
		slog.Info("Lifecycle policies run on a schedule",
			"manager", cfg.Lifecycle.Manager, "interval", cfg.Lifecycle.Interval.String())
	}

	// Initialize the objstore facade with simplified API
	if err := objstore.Initialize(&objstore.FacadeConfig{
		BackendConfigs: map[string]objstore.BackendConfig{
			"default": {
				Type:     cfg.Backend,
				Settings: cfg.StorageSettings(),
			},
		},
		DefaultBackend: "default",
	}); err != nil {
		slog.Error("Failed to initialize objstore facade", "error", err)
		return 1
	}

	slog.Info("Initialized storage backend", "backend", cfg.Backend)

	code := serve(cfg)

	// The server no longer uses the storage. Closing it lets a lifecycle pass
	// that is under way finish its current object.
	shutdown.DefaultStore()
	if code == 0 {
		slog.Info("MCP server stopped")
	}
	return code
}

// serve runs the MCP server on the default backend until a signal or an error
// stops it, and returns the exit code.
func serve(cfg *serverconfig.Config) int {
	// Before the first transport starts, so that a signal never ends the process
	// with the storage open.
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Enable replication on the default backend
	cfg.EnableReplication(objstore.EnableReplication)

	// Configure MCP server (Load has already validated the mode)
	config, err := cfg.MCPServerConfig(cfg.Middleware())
	if err != nil {
		slog.Error("Invalid MCP configuration", "error", err)
		return 2
	}
	config.Backend = "" // Use default backend

	server, err := mcpserver.NewServer(config)
	if err != nil {
		slog.Error("Failed to create MCP server", "error", err)
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start server (slog writes to stderr, keeping stdout free for stdio JSON-RPC)
	slog.Info("Starting MCP server", "mode", config.Mode, "addr", config.HTTPAddress)
	stopped := make(chan error, 1)
	go func() { stopped <- server.Start(ctx) }()

	select {
	case err = <-stopped:
	case sig := <-sigChan:
		slog.Info("Received signal", "signal", sig.String())
		cancel()
		wait := httpStopWait
		if config.Mode == mcpserver.ModeStdio {
			wait = stdioStopWait
		}
		select {
		case err = <-stopped:
		case <-time.After(wait):
			slog.Warn("Timed out waiting for the MCP server to stop")
		}
	}
	if err != nil {
		slog.Error("Server error", "error", err)
		return 1
	}
	return 0
}
