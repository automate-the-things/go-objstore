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

package mcp

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/audit"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/middleware"
	"github.com/sourcegraph/jsonrpc2"
)

// contextKey is a custom type for context keys to avoid collisions
type contextKey string

const (
	// principalContextKey holds the *adapters.Principal a gate authorized.
	principalContextKey contextKey = "principal"
)

// principalFromContext returns the principal a gate authorized, nil if none.
func principalFromContext(ctx context.Context) *adapters.Principal {
	principal, _ := ctx.Value(principalContextKey).(*adapters.Principal)
	return principal
}

// ServerMode defines the transport mode for the MCP server
type ServerMode string

const (
	// ModeStdio runs the server over stdin/stdout
	ModeStdio ServerMode = "stdio"
	// ModeHTTP runs the server over HTTP
	ModeHTTP ServerMode = "http"
)

// defaultMCPMaxBodySize is the default maximum request body size for MCP HTTP
// requests (100 MB, matching the REST server default).
const defaultMCPMaxBodySize int64 = 100 * 1024 * 1024

// DefaultHTTPAddress is the defaults-layer listen address for HTTP mode. It
// is the value DefaultServerConfig carries and NewServer applies when
// ServerConfig.HTTPAddress is empty; deployments override it through their
// configuration (for the objstore binaries: the mcp.addr key, the
// OBJSTORE_MCP_ADDR environment variable, or the address flag).
const DefaultHTTPAddress = ":8081"

// ServerConfig holds the server configuration
type ServerConfig struct {
	Mode           ServerMode
	HTTPAddress    string
	ResourcePrefix string

	// MaxBodySize is the maximum request body size in bytes for HTTP mode.
	// Defaults to defaultMCPMaxBodySize (100 MB) when zero.
	MaxBodySize int64

	// Logger is the pluggable logger adapter (default: DefaultLogger)
	Logger adapters.Logger

	// Authenticator is the pluggable authentication adapter for HTTP mode
	// (default: NoOpAuthenticator). Not used for stdio mode.
	Authenticator adapters.Authenticator

	// Authorizer is the pluggable authorization adapter.
	// For HTTP mode it is always enforced (default: NoOpAuthorizer = allow-all).
	// For stdio mode it is enforced when EnforceStdioAuthz is true (default:
	// false for backward compatibility; set to true to require the same RBAC
	// checks on stdio as HTTP). When left false, stdio is unauthenticated and
	// every method is allowed — this is acceptable only when access to the
	// stdio pipe is controlled at the OS level.
	Authorizer adapters.Authorizer

	// EnforceStdioAuthz, when true, runs the Authorizer for every JSON-RPC
	// request arriving over stdio. The anonymous principal (from
	// NoOpAuthenticator) is used because stdio carries no credential object.
	// Set this to true when pairing with a custom Authorizer that restricts
	// anonymous access. Ignored in HTTP mode (always enforced there).
	EnforceStdioAuthz bool

	// TLSConfig is the TLS/mTLS configuration for HTTP mode (optional)
	TLSConfig *adapters.TLSConfig

	// Backend is the name of the backend to use when using the facade.
	// If empty, the default backend is used.
	Backend string

	// AllowClientLocalArchiveDestinations lets archive and add-policy tool
	// calls name a local (filesystem path) destination. Off by default.
	AllowClientLocalArchiveDestinations bool

	// EnableRateLimit enables rate limiting (default: false). In stdio mode a
	// single shared bucket applies to the pipe.
	EnableRateLimit bool

	// RateLimitConfig is the rate limiting configuration.
	RateLimitConfig *middleware.RateLimitConfig

	// EnableAudit enables audit logging (default: false).
	EnableAudit bool

	// AuditLogger is the audit logger used when EnableAudit is set.
	AuditLogger auditlog.AuditLogger
}

// DefaultServerConfig returns a ServerConfig holding the defaults layer: HTTP
// mode on DefaultHTTPAddress with the default request body limit. Pluggable
// adapters are left nil and are defaulted by NewServer.
func DefaultServerConfig() *ServerConfig {
	return &ServerConfig{
		Mode:        ModeHTTP,
		HTTPAddress: DefaultHTTPAddress,
		MaxBodySize: defaultMCPMaxBodySize,
	}
}

// Server is the main MCP server
type Server struct {
	config          *ServerConfig
	toolRegistry    *ToolRegistry
	toolExecutor    *ToolExecutor
	resourceManager *ResourceManager
	rateLimiter     *middleware.RateLimiter
}

// NewServer creates a new MCP server using the ObjstoreFacade.
// The facade must be initialized before calling this function.
func NewServer(config *ServerConfig) (*Server, error) {
	// Verify facade is initialized
	if !objstore.IsInitialized() {
		return nil, objstore.ErrNotInitialized
	}

	// Set default resource prefix if not provided
	if config.ResourcePrefix == "" {
		config.ResourcePrefix = ""
	}

	defaults := DefaultServerConfig()

	// Set default HTTP listen address if not provided
	if config.HTTPAddress == "" {
		config.HTTPAddress = defaults.HTTPAddress
	}

	// Set default max body size if not provided
	if config.MaxBodySize <= 0 {
		config.MaxBodySize = defaults.MaxBodySize
	}

	// Set default logger if not provided
	if config.Logger == nil {
		config.Logger = adapters.NewDefaultLogger()
	}

	// Set default authenticator if not provided (for HTTP mode)
	if config.Authenticator == nil {
		config.Authenticator = adapters.NewNoOpAuthenticator()
	}

	// Set default authorizer if not provided (for HTTP mode)
	if config.Authorizer == nil {
		config.Authorizer = adapters.NewNoOpAuthorizer()
	}

	// Default the audit logger when auditing is enabled without one.
	if config.EnableAudit && config.AuditLogger == nil {
		config.AuditLogger = audit.NewDefaultAuditLogger()
	}

	// Initialize components
	toolRegistry := NewToolRegistry()
	toolRegistry.RegisterDefaultTools()

	toolExecutor := NewToolExecutor(config.Backend)
	toolExecutor.wireOpts = factory.WireOptions{AllowLocalDestinations: config.AllowClientLocalArchiveDestinations}
	resourceManager := NewResourceManager(config.Backend, config.ResourcePrefix)

	var rateLimiter *middleware.RateLimiter
	if config.EnableRateLimit {
		rateLimiter = middleware.NewRateLimiter(config.RateLimitConfig, config.Logger)
	}

	s := &Server{
		config:          config,
		toolRegistry:    toolRegistry,
		toolExecutor:    toolExecutor,
		resourceManager: resourceManager,
		rateLimiter:     rateLimiter,
	}
	// The put tool asks the same authorizer as the gates.
	toolExecutor.authorizer = func() adapters.Authorizer { return s.config.Authorizer }
	toolExecutor.logger = config.Logger
	return s, nil
}

// Start starts the MCP server
func (s *Server) Start(ctx context.Context) error {
	switch s.config.Mode {
	case ModeStdio:
		return s.startStdio(ctx)
	case ModeHTTP:
		return s.startHTTP(ctx)
	default:
		return ErrUnknownServerMode
	}
}

// startStdio starts the server in stdio mode
func (s *Server) startStdio(ctx context.Context) error {
	s.config.Logger.Info(ctx, "Starting MCP server in stdio mode")

	handler := NewRPCHandler(s)

	// Create a stream for stdin/stdout
	stream := jsonrpc2.NewBufferedStream(&stdioReadWriteCloser{
		reader: os.Stdin,
		writer: os.Stdout,
	}, jsonrpc2.VSCodeObjectCodec{})

	conn := jsonrpc2.NewConn(ctx, stream, jsonrpc2.HandlerWithError(handler.Handle))

	// Wait for context cancellation or connection close
	<-conn.DisconnectNotify()
	if s.rateLimiter != nil {
		s.rateLimiter.Stop()
	}
	s.config.Logger.Info(ctx, "MCP server (stdio mode) stopped")
	return nil
}

// startHTTP starts the server in HTTP mode
func (s *Server) startHTTP(ctx context.Context) error {
	address := s.config.HTTPAddress

	// Create HTTP mux for routing
	mux := http.NewServeMux()

	// Health endpoint (no authentication required)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK")) // #nosec G104 -- Error writing to response is non-critical for health check
	})

	// JSON-RPC handler; it authenticates and authorizes each request itself.
	mux.Handle("/", NewHTTPHandler(s))

	// Wrap the mux with the shared middleware stack. Order (outermost first):
	// request ID → rate limit → audit → mux, matching the REST server.
	var h http.Handler = mux
	if s.config.EnableAudit && s.config.AuditLogger != nil {
		h = audit.AuditHTTPMiddleware(s.config.AuditLogger)(h)
	}
	if s.rateLimiter != nil {
		h = s.rateLimiter.HTTPMiddleware(h)
	}
	h = middleware.RequestIDHTTPMiddleware(h)

	server := &http.Server{
		Addr:              address,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second, // Prevent slowloris attacks
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}

	// Configure TLS if provided. Build returns a nil *tls.Config when the
	// adapter config is disabled (the zero value); serve plaintext in that case.
	if s.config.TLSConfig != nil {
		tlsConfig, err := s.config.TLSConfig.Build()
		if err != nil {
			return err
		}
		if tlsConfig != nil {
			// Production floor: never serve TLS below 1.2 regardless of how the
			// adapter config was constructed.
			if tlsConfig.MinVersion < tls.VersionTLS12 {
				tlsConfig.MinVersion = tls.VersionTLS12
			}
			server.TLSConfig = tlsConfig
		}
	}

	// Start server in a goroutine
	errChan := make(chan error, 1)
	go func() {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			errChan <- err
			return
		}

		if server.TLSConfig != nil {
			s.config.Logger.Info(ctx, "Starting MCP server in HTTP mode with TLS",
				adapters.Field{Key: "address", Value: address},
			)
			if err := server.ServeTLS(listener, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errChan <- err
			}
		} else {
			s.config.Logger.Info(ctx, "Starting MCP server in HTTP mode",
				adapters.Field{Key: "address", Value: address},
			)
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errChan <- err
			}
		}
	}()

	// Wait for context cancellation or error
	select {
	case <-ctx.Done():
		s.config.Logger.Info(ctx, "Stopping MCP server (HTTP mode)")
		if s.rateLimiter != nil {
			s.rateLimiter.Stop()
		}
		return server.Shutdown(context.Background())
	case err := <-errChan:
		if s.rateLimiter != nil {
			s.rateLimiter.Stop()
		}
		return err
	}
}

// authenticationMiddleware wraps an HTTP handler with authentication and
// bounds the request body to prevent DoS via unbounded reads.
func (s *Server) authenticationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Bound the body early so every downstream read (auth, deriveMCPActionResource,
		// ServeHTTP) is protected.
		r.Body = http.MaxBytesReader(w, r.Body, s.config.MaxBodySize)

		// Authenticate the request
		principal, err := s.config.Authenticator.AuthenticateHTTP(r.Context(), r)
		if err == nil && principal == nil {
			err = adapters.ErrUnauthorized
		}
		if err != nil {
			s.config.Logger.Warn(r.Context(), "MCP HTTP authentication failed",
				adapters.Field{Key: fieldError, Value: err.Error()},
				adapters.Field{Key: "path", Value: r.URL.Path},
				adapters.Field{Key: "method", Value: r.Method},
			)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// Store principal in context and enrich a request-local logger.
		// Do NOT assign back to s.config.Logger — that would mutate shared
		// server state and cause a data race under concurrent requests.
		ctx := context.WithValue(r.Context(), principalContextKey, principal)
		r = r.WithContext(ctx)

		reqLogger := s.config.Logger.WithFields(
			adapters.Field{Key: "principal_id", Value: principal.ID},
			adapters.Field{Key: "principal_name", Value: principal.Name},
		)

		// Authorize the request. Peek at the JSON-RPC body to derive the
		// MCP method (and tool name for tools/call), then restore the body
		// for the downstream handler.
		action, resource, body, err := s.deriveMCPActionResource(r)
		if err != nil {
			reqLogger.Warn(ctx, "MCP HTTP request body not read",
				adapters.Field{Key: fieldError, Value: err.Error()},
				adapters.Field{Key: "path", Value: r.URL.Path},
			)
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err := s.config.Authorizer.Authorize(ctx, principal, action, resource); err != nil {
			reqLogger.Warn(ctx, "MCP HTTP authorization denied",
				adapters.Field{Key: fieldError, Value: err.Error()},
				adapters.Field{Key: "path", Value: r.URL.Path},
				adapters.Field{Key: "action", Value: action},
			)
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// mcpToolActions maps an MCP tool name to its required action per the standard
// taxonomy. Tools not present default to admin (deny-safe).
var mcpToolActions = map[string]string{
	"objstore_get":             adapters.ActionRead,
	"objstore_exists":          adapters.ActionRead,
	"objstore_get_metadata":    adapters.ActionRead,
	"objstore_list":            adapters.ActionList,
	putTool:                    adapters.ActionWrite,
	"objstore_update_metadata": adapters.ActionWrite,
	"objstore_delete":          adapters.ActionDelete,
}

// deriveMCPActionResource reads the request body and maps the MCP JSON-RPC
// method (and tool name for tools/call) to an (action, resource) pair. It
// returns the consumed body bytes so the caller can restore r.Body, or the error
// of a body it could not read to its end: the part before it can be a valid call.
// Read-only protocol methods (initialize, tools/list, resources/*, ping) map to
// read.
func (s *Server) deriveMCPActionResource(r *http.Request) (action, resource string, body []byte, err error) {
	body, err = io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return "", "", nil, err
	}

	var parsed struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &parsed) // #nosec G104 -- malformed bodies are rejected by the downstream handler

	if parsed.Method != methodToolsCall {
		// initialize, tools/list, resources/list, resources/read, ping.
		return adapters.ActionRead, "", body, nil
	}

	tool := parsed.Params.Name
	if act, ok := mcpToolActions[tool]; ok {
		return act, tool, body, nil
	}
	// Lifecycle/replication tools and any unmapped tool require admin.
	switch {
	case strings.Contains(tool, "replication"):
		return adapters.ActionAdmin, adapters.ResourceReplication, body, nil
	default:
		return adapters.ActionAdmin, adapters.ResourcePolicy, body, nil
	}
}

// ListTools returns all available tools
func (s *Server) ListTools() []Tool {
	return s.toolRegistry.ListTools()
}

// CallTool executes a tool. It is a direct call that passed no transport gate:
// a put stores an object only when the server's Authorizer grants write, and
// replaces one only when it grants overwrite too. The question is about the
// anonymous principal, or about the principal of the MCP request that ctx comes
// from. The default Authorizer grants both.
func (s *Server) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	return s.callTool(ctx, gateNone, name, args)
}

// callTool executes a tool for a transport handler, which says what its gate
// decided about the call.
func (s *Server) callTool(ctx context.Context, passed gate, name string, args map[string]any) (string, error) {
	// Verify tool exists
	if _, ok := s.toolRegistry.GetTool(name); !ok {
		return "", ErrUnknownTool
	}

	return s.toolExecutor.execute(ctx, passed, name, args)
}

// ListResources returns available resources
func (s *Server) ListResources(ctx context.Context, cursor string) ([]Resource, error) {
	return s.resourceManager.ListResources(ctx, cursor)
}

// ReadResource reads a resource's content
func (s *Server) ReadResource(ctx context.Context, uri string) (string, string, error) {
	return s.resourceManager.ReadResource(ctx, uri)
}

// stdioReadWriteCloser wraps stdin/stdout for use with jsonrpc2
type stdioReadWriteCloser struct {
	reader io.Reader
	writer io.Writer
}

func (rw *stdioReadWriteCloser) Read(p []byte) (int, error) {
	return rw.reader.Read(p)
}

func (rw *stdioReadWriteCloser) Write(p []byte) (int, error) {
	return rw.writer.Write(p)
}

func (rw *stdioReadWriteCloser) Close() error {
	// Don't actually close stdin/stdout
	return nil
}
