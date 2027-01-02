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
	"crypto/tls"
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
	quicserver "github.com/jeremyhahn/go-objstore/pkg/server/quic"
)

func main() {
	os.Exit(run(os.Args[0], os.Args[1:]))
}

// run opens the storage, serves it until the command is told to stop, and closes
// it. It returns the exit code.
func run(name string, args []string) int {
	cfg, err := serverconfig.Load(name, args, serverconfig.QUICServerDefaults(), serverconfig.BindQUICServerFlags)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		slog.Error("Invalid configuration", "error", err)
		return 2
	}

	slog.Info("Starting QUIC/HTTP3 Object Storage Server")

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

	code := serve(cfg)

	// The server no longer uses the storage. Closing it lets a lifecycle pass
	// that is under way finish its current object.
	shutdown.DefaultStore()
	if code == 0 {
		slog.Info("Server stopped successfully")
	}
	return code
}

// serve runs the QUIC server on the default backend until a signal or an error
// stops it, and returns the exit code.
func serve(cfg *serverconfig.Config) int {
	// Before the first transport starts, so that a signal never ends the process
	// with the storage open.
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Enable replication on the default backend
	cfg.EnableReplication(objstore.EnableReplication)

	// Configure TLS
	var tlsConfig *tls.Config
	var err error
	if cfg.QUIC.SelfSigned {
		slog.Warn("Using self-signed certificate. DO NOT USE IN PRODUCTION!")
		tlsConfig, err = quicserver.GenerateSelfSignedCert()
		if err != nil {
			slog.Error("Failed to generate self-signed certificate", "error", err)
			return 1
		}
	} else {
		if cfg.QUIC.TLSCert == "" || cfg.QUIC.TLSKey == "" {
			slog.Error("TLS certificate and key are required. Use -tlscert and -tlskey flags, or -selfsigned for testing")
			return 1
		}
		tlsConfig, err = quicserver.NewTLSConfig(cfg.QUIC.TLSCert, cfg.QUIC.TLSKey)
		if err != nil {
			slog.Error("Failed to load TLS configuration", "error", err)
			return 1
		}
	}

	// Create server options
	opts := cfg.QUICOptions(cfg.Middleware()).
		WithBackend(""). // Use default backend
		WithTLSConfig(tlsConfig)

	// Create and start server
	server, err := quicserver.New(opts)
	if err != nil {
		slog.Error("Failed to create QUIC server", "error", err)
		return 1
	}

	if err := server.Start(); err != nil {
		slog.Error("Failed to start QUIC server", "error", err)
		return 1
	}

	slog.Info("QUIC/HTTP3 server listening", "addr", server.Addr(), "backend", cfg.Backend, "protocol", "HTTP/3 over QUIC (TLS 1.3)")

	// Wait for interrupt signal
	sig := <-sigChan
	slog.Info("Received signal", "signal", sig.String())
	slog.Info("Shutting down gracefully")

	// Create shutdown context with timeout
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Stop server
	if err := server.Stop(ctx); err != nil {
		slog.Error("Error during shutdown", "error", err)
		return 1
	}
	return 0
}
