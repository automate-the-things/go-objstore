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
	grpcserver "github.com/jeremyhahn/go-objstore/pkg/server/grpc"
)

// stopWait is how long open calls may take to end after the signal.
var stopWait = 30 * time.Second

func main() {
	os.Exit(run(os.Args[0], os.Args[1:]))
}

// run opens the storage, serves it until the command is told to stop, and closes
// it. It returns the exit code.
func run(name string, args []string) int {
	cfg, err := serverconfig.Load(name, args, serverconfig.Defaults(), serverconfig.BindGRPCServerFlags)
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
	slog.Info("Server stopped")
	return code
}

// serve runs the gRPC server on the default backend until a signal or an error
// stops it, and returns the exit code.
func serve(cfg *serverconfig.Config) int {
	// Before the first transport starts, so that a signal never ends the process
	// with the storage open.
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Enable replication on the default backend
	cfg.EnableReplication(objstore.EnableReplication)

	// Create server options: address, and TLS when grpc.tls_cert/tls_key are set
	opts, err := cfg.GRPCOptions(cfg.Middleware())
	if err != nil {
		slog.Error("Failed to configure gRPC server", "error", err)
		return 1
	}
	opts = append(opts, grpcserver.WithBackend("")) // Use default backend
	if cfg.GRPCTLSEnabled() {
		slog.Info("TLS enabled")
	}

	// Create and start server
	server, err := grpcserver.NewServer(opts...)
	if err != nil {
		slog.Error("Failed to create gRPC server", "error", err)
		return 1
	}

	slog.Info("Starting gRPC server", "addr", cfg.GRPC.Addr)

	// Start server in goroutine
	errChan := make(chan error, 1)
	go func() {
		if err := server.Start(); err != nil {
			errChan <- err
		}
	}()

	// Wait for interrupt signal or error
	select {
	case err := <-errChan:
		slog.Error("Server error", "transport", "gRPC", "error", err)
	case sig := <-sigChan:
		slog.Info("Received signal", "signal", sig.String())
	}

	slog.Info("Shutting down gRPC server")
	// A graceful stop waits for every open call, so it gets a limit.
	stopped := make(chan struct{})
	go func() {
		server.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(stopWait):
		server.ForceStop()
	}
	return 0
}
