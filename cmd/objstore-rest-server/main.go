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
	restserver "github.com/jeremyhahn/go-objstore/pkg/server/rest"
)

func main() {
	os.Exit(run(os.Args[0], os.Args[1:]))
}

// run opens the storage, serves it until the command is told to stop, and closes
// it. It returns the exit code.
func run(name string, args []string) int {
	cfg, err := serverconfig.Load(name, args, serverconfig.RESTServerDefaults(), serverconfig.BindRESTServerFlags)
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

// serve runs the REST server on the default backend until a signal or an error
// stops it, and returns the exit code.
func serve(cfg *serverconfig.Config) int {
	// Before the first transport starts, so that a signal never ends the process
	// with the storage open.
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Enable replication on the default backend
	cfg.EnableReplication(objstore.EnableReplication)

	// Create server configuration
	config := cfg.RESTServerConfig(cfg.Middleware())

	// Create and start server (storage param is nil since handler uses facade)
	server, err := restserver.NewServer(nil, config)
	if err != nil {
		slog.Error("Failed to create REST server", "error", err)
		return 1
	}

	slog.Info("Starting REST server", "host", config.Host, "port", config.Port)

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
		slog.Error("Server error", "transport", "REST", "error", err)
	case sig := <-sigChan:
		slog.Info("Received signal", "signal", sig.String())
	}

	slog.Info("Shutting down REST server")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		slog.Error("REST server shutdown error", "error", err)
	}
	return 0
}
