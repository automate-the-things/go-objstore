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

package grpc

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"sync"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/audit"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/middleware"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"
)

// Structured log field keys used across the gRPC server.
const (
	fieldError  = "error"
	fieldMethod = "method"
)

// Server represents a gRPC server for object storage operations.
type Server struct {
	objstorepb.UnimplementedObjectStoreServer

	backend     string // Backend name (empty = default)
	opts        *ServerOptions
	grpcServer  *grpc.Server
	listener    net.Listener
	metrics     *MetricsCollector
	rateLimiter *middleware.RateLimiter
	mu          sync.RWMutex
}

// NewServer creates a new gRPC server instance using the ObjstoreFacade.
// The facade must be initialized before calling this function.
// The opts.Backend field specifies which backend to use (empty = default).
func NewServer(options ...ServerOption) (*Server, error) {
	opts := DefaultServerOptions()
	for _, opt := range options {
		opt(opts)
	}

	// Verify facade is initialized
	if !objstore.IsInitialized() {
		return nil, objstore.ErrNotInitialized
	}

	server := &Server{
		backend: opts.Backend,
		opts:    opts,
		metrics: NewMetricsCollector(),
	}

	return server, nil
}

// Start starts the gRPC server.
func (s *Server) Start() error {
	// Build server options first: a TLS config that fails to build must
	// stop the start before anything listens.
	serverOpts, err := s.buildServerOptions()
	if err != nil {
		s.opts.Logger.Error(context.Background(), "Failed to build TLS config",
			adapters.Field{Key: fieldError, Value: err.Error()},
		)
		return err
	}

	// Create listener
	listener, err := net.Listen("tcp", s.opts.Address)
	if err != nil {
		return err
	}

	// Create gRPC server
	grpcServer := grpc.NewServer(serverOpts...)

	// Store references with mutex protection
	s.mu.Lock()
	s.listener = listener
	s.grpcServer = grpcServer
	s.mu.Unlock()

	// Register the ObjectStore service
	objstorepb.RegisterObjectStoreServer(grpcServer, s)

	// Register health check service
	healthServer := health.NewServer()
	grpc_health_v1.RegisterHealthServer(grpcServer, healthServer)
	healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	healthServer.SetServingStatus("objstore.ObjectStore", grpc_health_v1.HealthCheckResponse_SERVING)

	// Enable reflection if configured
	if s.opts.EnableReflection {
		reflection.Register(grpcServer)
		s.opts.Logger.Info(context.Background(), "gRPC server reflection enabled")
	}

	s.opts.Logger.Info(context.Background(), "Starting gRPC server",
		adapters.Field{Key: "address", Value: s.opts.Address},
	)

	// Start serving (this blocks)
	if err := grpcServer.Serve(listener); err != nil {
		return err
	}

	return nil
}

// Stop gracefully stops the gRPC server.
func (s *Server) Stop() {
	s.mu.RLock()
	grpcServer := s.grpcServer
	limiter := s.rateLimiter
	s.mu.RUnlock()

	if limiter != nil {
		limiter.Stop()
	}
	if grpcServer != nil {
		s.opts.Logger.Info(context.Background(), "Gracefully stopping gRPC server")
		grpcServer.GracefulStop()
		s.opts.Logger.Info(context.Background(), "gRPC server stopped")
	}
}

// ForceStop forcefully stops the gRPC server.
func (s *Server) ForceStop() {
	s.mu.RLock()
	grpcServer := s.grpcServer
	limiter := s.rateLimiter
	s.mu.RUnlock()

	if limiter != nil {
		limiter.Stop()
	}
	if grpcServer != nil {
		s.opts.Logger.Warn(context.Background(), "Force stopping gRPC server")
		grpcServer.Stop()
		s.opts.Logger.Info(context.Background(), "gRPC server stopped")
	}
}

// GetMetrics returns the current server metrics.
func (s *Server) GetMetrics() map[string]any {
	return s.metrics.GetMetrics()
}

// GetAddress returns the server's listening address.
func (s *Server) GetAddress() string {
	s.mu.RLock()
	listener := s.listener
	s.mu.RUnlock()

	if listener != nil {
		return listener.Addr().String()
	}
	return s.opts.Address
}

// buildServerOptions constructs the gRPC server options based on configuration.
func (s *Server) buildServerOptions() ([]grpc.ServerOption, error) {
	var opts []grpc.ServerOption

	// Add TLS credentials if configured (prefer AdapterTLSConfig). A TLS
	// config that fails to build stops the start: serving without TLS (and
	// without the client certificate check) would fail open.
	if s.opts.AdapterTLSConfig != nil {
		tlsConfig, err := s.opts.AdapterTLSConfig.Build()
		if err != nil {
			return nil, fmt.Errorf("grpc: build TLS config: %w", err)
		}
		creds := credentials.NewTLS(tlsConfig)
		opts = append(opts, grpc.Creds(creds))
		s.opts.Logger.Info(context.Background(), "gRPC TLS enabled",
			adapters.Field{Key: "tls_mode", Value: s.opts.AdapterTLSConfig.Mode},
		)
	} else if s.opts.TLSConfig != nil {
		creds := credentials.NewTLS(s.opts.TLSConfig)
		opts = append(opts, grpc.Creds(creds))
		s.opts.Logger.Info(context.Background(), "gRPC TLS enabled (legacy config)")
	}

	// Set max concurrent streams
	opts = append(opts, grpc.MaxConcurrentStreams(s.opts.MaxConcurrentStreams))

	// Set max message sizes
	opts = append(opts,
		grpc.MaxRecvMsgSize(s.opts.MaxReceiveMessageSize),
		grpc.MaxSendMsgSize(s.opts.MaxSendMessageSize),
	)

	// Keep the received size of a policy message for its own, lower limit
	opts = append(opts, grpc.StatsHandler(policySizeHandler{}))

	// Set keepalive parameters
	opts = append(opts, grpc.KeepaliveParams(keepalive.ServerParameters{
		Time:    s.opts.KeepAliveTime,
		Timeout: s.opts.KeepAliveTimeout,
	}))

	// Build interceptor chains
	// Order: recovery → request ID → rate limit → auth → logging → metrics → custom
	unaryInterceptors := []grpc.UnaryServerInterceptor{
		RecoveryUnaryInterceptor(), // Always add recovery first
	}

	streamInterceptors := []grpc.StreamServerInterceptor{
		RecoveryStreamInterceptor(), // Always add recovery first
	}

	// Add request ID interceptors if enabled
	if s.opts.EnableRequestID {
		unaryInterceptors = append(unaryInterceptors, middleware.RequestIDUnaryInterceptor())
		streamInterceptors = append(streamInterceptors, middleware.RequestIDStreamInterceptor())
	}

	// Add rate limiting interceptors if enabled. Unary and stream interceptors
	// share one limiter so they draw from the same buckets; it is stopped in
	// Stop/ForceStop.
	if s.opts.EnableRateLimit {
		limiter := middleware.NewRateLimiter(s.opts.RateLimitConfig, s.opts.Logger)
		s.mu.Lock()
		s.rateLimiter = limiter
		s.mu.Unlock()
		unaryInterceptors = append(unaryInterceptors, limiter.UnaryInterceptor())
		streamInterceptors = append(streamInterceptors, limiter.StreamInterceptor())
	}

	// Add audit interceptors if enabled (should be before auth to catch all requests)
	if s.opts.EnableAudit && s.opts.AuditLogger != nil {
		unaryInterceptors = append(unaryInterceptors, audit.AuditUnaryInterceptor(s.opts.AuditLogger))
		streamInterceptors = append(streamInterceptors, audit.AuditStreamInterceptor(s.opts.AuditLogger))
	}

	// Add authentication interceptors (always enabled, uses NoOpAuthenticator by default)
	unaryInterceptors = append(unaryInterceptors, AuthenticationUnaryInterceptor(s.opts.Authenticator, s.opts.Logger))
	streamInterceptors = append(streamInterceptors, AuthenticationStreamInterceptor(s.opts.Authenticator, s.opts.Logger))

	// Add authorization interceptors (always enabled, uses NoOpAuthorizer by default).
	// Runs after authentication so the principal is available in context.
	authorizer := s.opts.Authorizer
	if authorizer == nil {
		authorizer = adapters.NewNoOpAuthorizer()
	}
	unaryInterceptors = append(unaryInterceptors, AuthorizationUnaryInterceptor(authorizer, s.opts.Logger))
	streamInterceptors = append(streamInterceptors, AuthorizationStreamInterceptor(authorizer, s.opts.Logger))

	// Add logging interceptors
	if s.opts.EnableLogging {
		unaryInterceptors = append(unaryInterceptors, LoggingUnaryInterceptor(s.opts.Logger))
		streamInterceptors = append(streamInterceptors, LoggingStreamInterceptor(s.opts.Logger))
	}

	// Add metrics interceptors
	if s.opts.EnableMetrics {
		unaryInterceptors = append(unaryInterceptors, MetricsUnaryInterceptor(s.metrics))
		streamInterceptors = append(streamInterceptors, MetricsStreamInterceptor(s.metrics))
	}

	// Add custom interceptors
	unaryInterceptors = append(unaryInterceptors, s.opts.UnaryInterceptors...)
	streamInterceptors = append(streamInterceptors, s.opts.StreamInterceptors...)

	// Chain all interceptors
	if len(unaryInterceptors) > 0 {
		opts = append(opts, grpc.ChainUnaryInterceptor(unaryInterceptors...))
	}

	if len(streamInterceptors) > 0 {
		opts = append(opts, grpc.ChainStreamInterceptor(streamInterceptors...))
	}

	return opts, nil
}

// WithTLSFromFiles is a helper to create a TLS config from certificate files.
func WithTLSFromFiles(certFile, keyFile string) (ServerOption, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}

	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}

	return WithTLS(tlsConfig), nil
}
