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

package quic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	servererrors "github.com/jeremyhahn/go-objstore/pkg/server/errors"
	"github.com/jeremyhahn/go-objstore/pkg/server/internal/policyrequest"
	"github.com/jeremyhahn/go-objstore/pkg/server/metrics"
)

// Constants
const (
	actionDelete  = "delete"
	actionArchive = "archive"
)

// Response and log field keys used across the QUIC server.
const (
	fieldError   = "error"
	fieldKey     = "key"
	fieldMessage = "message"
	fieldSuccess = "success"
	fieldMethod  = "method"
	fieldStatus  = "status"
	fieldPath    = "path"
)

// contextKey is a custom type for context keys to avoid collisions
type contextKey string

const (
	// principalContextKey is the context key for storing the authenticated principal
	principalContextKey contextKey = "principal"
)

// Handler implements HTTP/3 request handlers for object storage operations.
type Handler struct {
	backend            string // Backend name (empty = default)
	maxRequestBodySize int64
	readTimeout        time.Duration
	writeTimeout       time.Duration
	logger             adapters.Logger
	authenticator      adapters.Authenticator
	authorizer         adapters.Authorizer
	allowedOrigins     []string
	wireOpts           factory.WireOptions // how archiver settings a client sent are treated
}

// NewHandler creates a new HTTP/3 handler using the ObjstoreFacade.
// The facade must be initialized before calling this function.
//
// allowedOrigins controls CORS behavior: when empty/nil (or ["*"]), all origins
// are allowed without credentials; when set to a specific allowlist, only those
// origins are echoed back and credentials are permitted.
func NewHandler(backend string, maxRequestBodySize int64, readTimeout, writeTimeout time.Duration, logger adapters.Logger, authenticator adapters.Authenticator, authorizer adapters.Authorizer, allowedOrigins []string) (*Handler, error) {
	if !objstore.IsInitialized() {
		return nil, objstore.ErrNotInitialized
	}
	if authorizer == nil {
		authorizer = adapters.NewNoOpAuthorizer()
	}
	return &Handler{
		backend:            backend,
		maxRequestBodySize: maxRequestBodySize,
		readTimeout:        readTimeout,
		writeTimeout:       writeTimeout,
		logger:             logger,
		authenticator:      authenticator,
		authorizer:         authorizer,
		allowedOrigins:     allowedOrigins,
	}, nil
}

// keyRef builds a key reference with optional backend prefix.
func (h *Handler) keyRef(key string) string {
	if h.backend == "" {
		return key
	}
	return h.backend + ":" + key
}

// setCORSHeaders applies CORS response headers based on the handler's allowed
// origins configuration.
//
//   - When allowedOrigins is empty/nil (or ["*"]), all origins are allowed via
//     "Access-Control-Allow-Origin: *" and credentials are NOT sent, since the
//     wildcard origin combined with credentials is invalid per the Fetch
//     standard.
//   - When allowedOrigins is a specific allowlist, the request's Origin header
//     is echoed back (with "Vary: Origin") only if it is allowlisted, and in
//     that case "Access-Control-Allow-Credentials: true" is also sent. A
//     non-allowlisted Origin receives no "Access-Control-Allow-Origin" header.
func (h *Handler) setCORSHeaders(w http.ResponseWriter, r *http.Request) {
	header := w.Header()

	if len(h.allowedOrigins) == 0 || (len(h.allowedOrigins) == 1 && h.allowedOrigins[0] == "*") {
		header.Set("Access-Control-Allow-Origin", "*")
	} else {
		origin := r.Header.Get("Origin")
		if originAllowed(origin, h.allowedOrigins) {
			header.Set("Access-Control-Allow-Origin", origin)
			header.Add("Vary", "Origin")
			header.Set("Access-Control-Allow-Credentials", "true")
		}
	}

	header.Set("Access-Control-Allow-Methods", "GET, PUT, DELETE, HEAD, PATCH, POST, OPTIONS")
	header.Set("Access-Control-Allow-Headers", "Content-Type, Content-Length, Authorization")
}

// originAllowed reports whether the given request origin is present in the
// allowlist. An empty origin never matches.
func originAllowed(origin string, allowedOrigins []string) bool {
	if origin == "" {
		return false
	}
	for _, allowed := range allowedOrigins {
		if allowed == origin {
			return true
		}
	}
	return false
}

// ServeHTTP handles HTTP/3 requests and routes them to appropriate handlers.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	// Wrap the writer so we can record the response status for metrics.
	rw := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
	w = rw
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(r.Context(), "[QUIC] Panic recovered",
				slog.Any("panic", rec),
				slog.String(fieldPath, r.URL.Path),
				slog.String(fieldMethod, r.Method),
			)
			if !rw.wroteHeader {
				http.Error(w, "internal server error", http.StatusInternalServerError)
				metrics.Default.RecordRequest(metrics.TransportQUIC, strconv.Itoa(http.StatusInternalServerError), time.Since(start))
				return
			}
			// Headers already sent: a 500 cannot be delivered, so record the
			// failure and abort the stream rather than letting the client take
			// a truncated body for a complete 2xx response.
			rw.statusCode = http.StatusInternalServerError
			metrics.Default.RecordRequest(metrics.TransportQUIC, strconv.Itoa(rw.statusCode), time.Since(start))
			panic(http.ErrAbortHandler)
		}
		metrics.Default.RecordRequest(metrics.TransportQUIC, strconv.Itoa(rw.statusCode), time.Since(start))
	}()

	// Set CORS headers for cross-origin requests
	h.setCORSHeaders(w, r)

	// Handle preflight OPTIONS request
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	// Skip authentication for health endpoint
	if r.URL.Path == "/health" {
		rw := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
		h.handleHealth(rw, r)
		return
	}

	// Authenticate the request
	principal, err := h.authenticator.AuthenticateHTTP(r.Context(), r)
	if err != nil {
		h.logger.Warn(r.Context(), "QUIC authentication failed",
			adapters.Field{Key: fieldError, Value: err.Error()},
			adapters.Field{Key: fieldPath, Value: r.URL.Path},
			adapters.Field{Key: fieldMethod, Value: r.Method},
		)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Add principal to context and enrich a request-local logger.
	// Do NOT assign back to h.logger — that would mutate shared handler state
	// and cause a data race under concurrent requests.
	ctx := context.WithValue(r.Context(), principalContextKey, principal)
	r = r.WithContext(ctx)

	reqLogger := h.logger.WithFields(
		adapters.Field{Key: "principal_id", Value: principal.ID},
		adapters.Field{Key: "principal_name", Value: principal.Name},
	)

	// Authorize the request after successful authentication.
	action, resource := deriveActionResource(r)
	if err := h.authorizer.Authorize(ctx, principal, action, resource); err != nil {
		reqLogger.Warn(ctx, "QUIC authorization denied",
			adapters.Field{Key: fieldError, Value: err.Error()},
			adapters.Field{Key: fieldPath, Value: r.URL.Path},
			adapters.Field{Key: fieldMethod, Value: r.Method},
		)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	// rw (declared at the top of ServeHTTP) wraps w and captures the status
	// code for logging and metrics.

	// Route based on path
	switch {
	case strings.HasPrefix(r.URL.Path, "/metadata/"):
		h.handleGetMetadata(rw, r)
	case strings.HasPrefix(r.URL.Path, "/exists/"):
		h.handleExistsHead(rw, r)
	case strings.HasPrefix(r.URL.Path, "/objects/"):
		h.handleObject(rw, r)
	case r.URL.Path == "/objects":
		h.handleList(rw, r)
	case r.URL.Path == "/archive":
		h.handleArchive(rw, r)
	case r.URL.Path == "/policies/apply":
		h.handleApplyPolicies(rw, r)
	case r.URL.Path == "/policies":
		h.handlePolicies(rw, r)
	case strings.HasPrefix(r.URL.Path, "/policies/"):
		h.handlePolicyByID(rw, r)
	case r.URL.Path == "/replication/trigger":
		h.handleTriggerReplication(rw, r)
	case r.URL.Path == "/replication/policies":
		h.handleReplicationPolicies(rw, r)
	case strings.HasPrefix(r.URL.Path, "/replication/policies/"):
		h.handleReplicationPolicyByID(rw, r)
	case strings.HasPrefix(r.URL.Path, "/replication/status/"):
		h.handleGetReplicationStatus(rw, r)
	default:
		http.Error(rw, "not found", http.StatusNotFound)
	}

	// Log the request using the request-local enriched logger.
	duration := time.Since(start)
	fields := []adapters.Field{
		{Key: fieldMethod, Value: r.Method},
		{Key: fieldPath, Value: r.URL.Path},
		{Key: fieldStatus, Value: rw.statusCode},
		{Key: "duration", Value: duration.String()},
		{Key: "protocol", Value: "HTTP/3"},
	}

	switch {
	case rw.statusCode >= 500:
		reqLogger.Error(r.Context(), "QUIC request completed", fields...)
	case rw.statusCode >= 400:
		reqLogger.Warn(r.Context(), "QUIC request completed", fields...)
	default:
		reqLogger.Info(r.Context(), "QUIC request completed", fields...)
	}
}

// responseWriter wraps http.ResponseWriter to capture the status code
type responseWriter struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.wroteHeader = true
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	// An implicit 200 is sent on the first Write without WriteHeader.
	rw.wroteHeader = true
	return rw.ResponseWriter.Write(b)
}

// writeBackendError classifies a backend error through the shared taxonomy
// (common.Classify) and writes the matching HTTP status, so QUIC reports the
// same class of failure as the other transports. When the request context has
// already expired, the context error takes precedence so backend errors that
// do not wrap it still map to the canonical timeout (504) or cancellation
// (499) status instead of masquerading as another failure class.
func writeBackendError(ctx context.Context, w http.ResponseWriter, err error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	code, message := servererrors.HTTPStatus(err)
	http.Error(w, message, code)
}

// handleHealth handles health check requests.
func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]string{
		fieldStatus: "healthy",
		"protocol":  "HTTP/3",
	}); err != nil {
		h.logger.Error(r.Context(), "failed to encode health response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handleObject handles requests for individual objects.
func (h *Handler) handleObject(w http.ResponseWriter, r *http.Request) {
	// Extract key from path
	key := strings.TrimPrefix(r.URL.Path, "/objects/")
	if key == "" {
		http.Error(w, "invalid key", http.StatusBadRequest)
		return
	}

	// Decode URL-encoded key
	key = path.Clean(key)

	// Check for exists query parameter
	if r.Method == http.MethodGet && r.URL.Query().Get("exists") != "" {
		h.handleExists(w, r, key)
		return
	}

	// Check for metadata update via PATCH
	if r.Method == http.MethodPatch {
		h.handleUpdateMetadata(w, r, key)
		return
	}

	switch r.Method {
	case http.MethodPut:
		h.handlePut(w, r, key)
	case http.MethodGet:
		h.handleGet(w, r, key)
	case http.MethodDelete:
		h.handleDelete(w, r, key)
	case http.MethodHead:
		h.handleHead(w, r, key)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handlePut handles PUT requests to store objects.
func (h *Handler) handlePut(w http.ResponseWriter, r *http.Request, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), h.writeTimeout)
	defer cancel()

	// Check content length
	if r.ContentLength > h.maxRequestBodySize {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}

	// Limit request body size
	limitedReader := io.LimitReader(r.Body, h.maxRequestBodySize)

	// Extract metadata from headers
	metadata := &common.Metadata{
		ContentType:     r.Header.Get("Content-Type"),
		ContentEncoding: r.Header.Get("Content-Encoding"),
		Custom:          make(map[string]string),
	}

	// Extract custom metadata from X-Meta-* headers
	for headerName, values := range r.Header {
		if strings.HasPrefix(headerName, "X-Meta-") && len(values) > 0 {
			metaKey := strings.TrimPrefix(headerName, "X-Meta-")
			metadata.Custom[metaKey] = values[0]
		}
	}

	// Store the object using facade
	err := objstore.PutWithMetadata(ctx, h.keyRef(key), limitedReader, metadata)
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(map[string]string{
		fieldKey:     key,
		fieldMessage: "object stored successfully",
	}); err != nil {
		// Log error but response already started
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handleGet handles GET requests to retrieve objects.
func (h *Handler) handleGet(w http.ResponseWriter, r *http.Request, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), h.readTimeout)
	defer cancel()

	// Get object metadata first using facade
	info, err := objstore.GetMetadata(ctx, h.keyRef(key))
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}
	if info == nil {
		http.Error(w, "object not found", http.StatusNotFound)
		return
	}

	// Get object data using facade
	reader, err := objstore.GetWithContext(ctx, h.keyRef(key))
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}
	defer func() { _ = reader.Close() }()

	// Set response headers
	if info.ContentType != "" {
		w.Header().Set("Content-Type", info.ContentType)
	}
	if info.ContentEncoding != "" {
		w.Header().Set("Content-Encoding", info.ContentEncoding)
	}
	if info.ETag != "" {
		w.Header().Set("ETag", info.ETag)
	}
	w.Header().Set("Last-Modified", info.LastModified.Format(http.TimeFormat))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size))

	// Set custom metadata headers
	if info.Custom != nil {
		for k, v := range info.Custom {
			w.Header().Set("X-Meta-"+k, v)
		}
	}

	// Copy object data to response
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, reader); err != nil {
		// Cannot send error headers after data has been written
		// Log error or use middleware to handle this
		return
	}
}

// handleDelete handles DELETE requests to remove objects.
func (h *Handler) handleDelete(w http.ResponseWriter, r *http.Request, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), h.writeTimeout)
	defer cancel()

	// Delete the object using facade
	err := objstore.DeleteWithContext(ctx, h.keyRef(key))
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleHead handles HEAD requests to get object metadata.
func (h *Handler) handleHead(w http.ResponseWriter, r *http.Request, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), h.readTimeout)
	defer cancel()

	// Get object metadata using facade
	info, err := objstore.GetMetadata(ctx, h.keyRef(key))
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}
	if info == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	// Set response headers
	if info.ContentType != "" {
		w.Header().Set("Content-Type", info.ContentType)
	}
	if info.ContentEncoding != "" {
		w.Header().Set("Content-Encoding", info.ContentEncoding)
	}
	if info.ETag != "" {
		w.Header().Set("ETag", info.ETag)
	}
	w.Header().Set("Last-Modified", info.LastModified.Format(http.TimeFormat))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size))

	// Set custom metadata headers
	if info.Custom != nil {
		for k, v := range info.Custom {
			w.Header().Set("X-Meta-"+k, v)
		}
	}

	w.WriteHeader(http.StatusOK)
}

// metadataResponse mirrors the REST ObjectResponse JSON shape so that QUIC
// metadata consumers receive the same schema as REST/gRPC/MCP/Unix.
type metadataResponse struct {
	Key         string            `json:"key"`
	Size        int64             `json:"size"`
	Modified    string            `json:"modified,omitempty"`
	ETag        string            `json:"etag,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// handleExistsHead handles HEAD /exists/<key> requests. Per the OpenAPI
// contract (and matching the REST route) existence is signaled by the status
// code alone: 200 when present, 404 when absent, no body. The legacy
// GET /objects/<key>?exists= query variant is preserved in handleObject.
func (h *Handler) handleExistsHead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	key := strings.TrimPrefix(r.URL.Path, "/exists/")
	if key == "" {
		http.Error(w, "key is required", http.StatusBadRequest)
		return
	}

	exists, err := objstore.Exists(r.Context(), h.keyRef(key))
	if err != nil {
		writeBackendError(r.Context(), w, err)
		return
	}

	if !exists {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handleGetMetadata handles GET /metadata/<key> requests, returning object
// metadata as a JSON body. This mirrors the REST GET /metadata/*key route,
// keeping the existing HEAD /objects/<key> behavior unchanged.
func (h *Handler) handleGetMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	key := strings.TrimPrefix(r.URL.Path, "/metadata/")
	key = path.Clean(key)
	if key == "" || key == "." {
		http.Error(w, "key is required", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.readTimeout)
	defer cancel()

	info, err := objstore.GetMetadata(ctx, h.keyRef(key))
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}
	if info == nil {
		http.Error(w, "object not found", http.StatusNotFound)
		return
	}

	resp := metadataResponse{
		Key:         key,
		Size:        info.Size,
		ETag:        info.ETag,
		ContentType: info.ContentType,
	}
	if !info.LastModified.IsZero() {
		resp.Modified = info.LastModified.Format("2006-01-02T15:04:05Z07:00")
	}
	if len(info.Custom) > 0 {
		resp.Metadata = info.Custom
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		h.logger.Error(r.Context(), "failed to encode metadata response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handleList handles GET requests to list objects.
func (h *Handler) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.readTimeout)
	defer cancel()

	// Parse query parameters
	query := r.URL.Query()
	options := &common.ListOptions{
		Prefix:       query.Get("prefix"),
		Delimiter:    query.Get("delimiter"),
		ContinueFrom: query.Get("continue"),
	}

	// Parse max results
	if maxStr := query.Get("max"); maxStr != "" {
		var maxResults int
		if _, err := fmt.Sscanf(maxStr, "%d", &maxResults); err == nil {
			options.MaxResults = maxResults
		}
	}

	// List objects using facade
	result, err := objstore.ListWithOptions(ctx, h.backend, options)
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	// Build response
	response := map[string]any{
		"objects":   result.Objects,
		"truncated": result.Truncated,
	}

	if len(result.CommonPrefixes) > 0 {
		response["prefixes"] = result.CommonPrefixes
	}

	if result.NextToken != "" {
		response["next_token"] = result.NextToken
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		// Log error but response already started
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handleExists handles requests to check if an object exists.
func (h *Handler) handleExists(w http.ResponseWriter, r *http.Request, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), h.readTimeout)
	defer cancel()

	// Check existence using facade
	exists, err := objstore.Exists(ctx, h.keyRef(key))
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]bool{
		"exists": exists,
	}); err != nil {
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handleUpdateMetadata handles PATCH requests to update object metadata.
func (h *Handler) handleUpdateMetadata(w http.ResponseWriter, r *http.Request, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), h.writeTimeout)
	defer cancel()

	// Parse request body
	var req struct {
		ContentType     string            `json:"content_type,omitempty"`
		ContentEncoding string            `json:"content_encoding,omitempty"`
		Custom          map[string]string `json:"custom,omitempty"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, common.SanitizeErrorMessage(err), http.StatusBadRequest)
		return
	}

	// Build metadata
	metadata := &common.Metadata{
		ContentType:     req.ContentType,
		ContentEncoding: req.ContentEncoding,
		Custom:          req.Custom,
	}

	// Update metadata using facade
	err := objstore.UpdateMetadata(ctx, h.keyRef(key), metadata)
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]string{
		fieldMessage: "metadata updated successfully",
		fieldKey:     key,
	}); err != nil {
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handleArchive handles POST requests to archive objects.
func (h *Handler) handleArchive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.writeTimeout)
	defer cancel()

	// Parse request body
	var req struct {
		Key                 string            `json:"key"`
		DestinationType     string            `json:"destination_type"`
		DestinationSettings map[string]string `json:"destination_settings,omitempty"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, common.SanitizeErrorMessage(err), http.StatusBadRequest)
		return
	}

	if req.Key == "" {
		http.Error(w, "key is required", http.StatusBadRequest)
		return
	}

	if req.DestinationType == "" {
		http.Error(w, "destination_type is required", http.StatusBadRequest)
		return
	}

	// Create archiver from factory
	archiver, err := createArchiver(req.DestinationType, req.DestinationSettings, h.wireOpts)
	if err != nil {
		http.Error(w, common.SanitizeErrorMessage(err), http.StatusBadRequest)
		return
	}

	// Archive the object using facade
	err = objstore.Archive(h.keyRef(req.Key), archiver)
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]string{
		fieldMessage:  "object archived successfully",
		fieldKey:      req.Key,
		"destination": req.DestinationType,
	}); err != nil {
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handlePolicies handles GET and POST requests for lifecycle policies.
func (h *Handler) handlePolicies(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.handleGetPolicies(w, r)
	case http.MethodPost:
		h.handleAddPolicy(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// refusePolicyRequest returns the error of a lifecycle policy request that must
// not act: its body is over the limit of the server or malformed, or it names a
// bucket.
func (h *Handler) refusePolicyRequest(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength > h.maxRequestBodySize {
		return &http.MaxBytesError{Limit: h.maxRequestBodySize}
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, h.maxRequestBodySize)
	}
	return policyrequest.RefuseBucketRequest(r)
}

// handleGetPolicies handles GET requests to list lifecycle policies.
func (h *Handler) handleGetPolicies(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), h.readTimeout)
	defer cancel()

	if err := h.refusePolicyRequest(w, r); err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	prefix := r.URL.Query().Get("prefix")

	// Get policies using facade
	policies, err := objstore.GetPolicies(h.backend)
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	// Filter by prefix if specified
	var filteredPolicies []common.LifecyclePolicy
	for _, policy := range policies {
		if prefix == "" || policy.Prefix == prefix {
			filteredPolicies = append(filteredPolicies, policy)
		}
	}

	// Convert policies to JSON-friendly format
	policyResults := make([]map[string]any, len(filteredPolicies))
	for i, policy := range filteredPolicies {
		policyResults[i] = map[string]any{
			"id":                policy.ID,
			"prefix":            policy.Prefix,
			"retention_seconds": int64(policy.Retention.Seconds()),
			"action":            policy.Action,
		}
		if providerrule.Marked(&policy) {
			policyResults[i]["provider_only"] = true
		}
		if policy.KeepNewest != 0 {
			policyResults[i]["keep_newest"] = policy.KeepNewest
		}
	}

	response := map[string]any{
		"policies": policyResults,
		"count":    len(policyResults),
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// errNullPrefix is the answer to a policy request with a null prefix.
var errNullPrefix = errors.New("prefix must be a string, not null")

// policyPrefix is the prefix of an add-policy request. encoding/json reads a
// null into a string as "", which covers every object, so null is refused.
type policyPrefix string

// UnmarshalJSON implements json.Unmarshaler.
func (p *policyPrefix) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errNullPrefix
	}
	return json.Unmarshal(data, (*string)(p))
}

// errBadKeepNewest is the answer to a policy request with a bad keep_newest.
var errBadKeepNewest = errors.New("keep_newest must be a whole number from 0 to 2147483647")

// keepNewestCount is the keep_newest of an add-policy request. It has the range
// of the gRPC field. encoding/json reads a null into a number as 0, which makes
// the policy remove backup sets it was to keep, so null is refused.
type keepNewestCount int32

// UnmarshalJSON implements json.Unmarshaler.
func (n *keepNewestCount) UnmarshalJSON(data []byte) error {
	var count *int32
	if err := json.Unmarshal(data, &count); err != nil || count == nil || *count < 0 {
		return errBadKeepNewest
	}
	*n = keepNewestCount(*count)
	return nil
}

// handleAddPolicy handles POST requests to add a lifecycle policy.
func (h *Handler) handleAddPolicy(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), h.writeTimeout)
	defer cancel()

	if err := h.refusePolicyRequest(w, r); err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	// Parse request body
	var req struct {
		ID                  string            `json:"id"`
		Prefix              policyPrefix      `json:"prefix,omitempty"`
		RetentionSeconds    int64             `json:"retention_seconds"`
		Action              string            `json:"action"`
		DestinationType     string            `json:"destination_type,omitempty"`
		DestinationSettings map[string]string `json:"destination_settings,omitempty"`
		ProviderOnly        bool              `json:"provider_only,omitempty"`
		KeepNewest          keepNewestCount   `json:"keep_newest,omitempty"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); errors.Is(err, errNullPrefix) {
		http.Error(w, errNullPrefix.Error(), http.StatusBadRequest)
		return
	} else if errors.Is(err, errBadKeepNewest) {
		http.Error(w, errBadKeepNewest.Error(), http.StatusBadRequest)
		return
	} else if err != nil {
		http.Error(w, common.SanitizeErrorMessage(err), http.StatusBadRequest)
		return
	}

	if req.ID == "" {
		http.Error(w, "policy ID is required", http.StatusBadRequest)
		return
	}

	if req.Action == "" {
		http.Error(w, "action is required", http.StatusBadRequest)
		return
	}

	if req.Action != actionDelete && req.Action != actionArchive {
		http.Error(w, "action must be 'delete' or 'archive'", http.StatusBadRequest)
		return
	}

	if req.ProviderOnly {
		writeBackendError(ctx, w, common.ErrProviderOnlyPolicy)
		return
	}

	retention, err := lifecycle.RetentionFromSeconds(req.RetentionSeconds)
	if err != nil {
		http.Error(w, "invalid retention_seconds: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Build lifecycle policy
	policy := common.LifecyclePolicy{
		ID:         req.ID,
		Prefix:     string(req.Prefix),
		Retention:  retention,
		Action:     req.Action,
		KeepNewest: int(req.KeepNewest),
	}

	// Create archiver if action is "archive"
	if req.Action == "archive" {
		if req.DestinationType == "" {
			http.Error(w, "destination_type required for archive action", http.StatusBadRequest)
			return
		}

		archiver, err := createArchiver(req.DestinationType, req.DestinationSettings, h.wireOpts)
		if err != nil {
			http.Error(w, common.SanitizeErrorMessage(err), http.StatusBadRequest)
			return
		}
		policy.Destination = archiver
	}

	// Add policy using facade
	err = objstore.AddPolicy(h.backend, policy)
	if err != nil {
		// Classify maps "policy already exists" to 409 Conflict.
		writeBackendError(ctx, w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(map[string]string{
		fieldMessage: "policy added successfully",
		"id":         req.ID,
	}); err != nil {
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handlePolicyByID handles DELETE requests for individual policies.
func (h *Handler) handlePolicyByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.writeTimeout)
	defer cancel()

	if err := h.refusePolicyRequest(w, r); err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	// Extract policy ID from path
	id := strings.TrimPrefix(r.URL.Path, "/policies/")
	if id == "" {
		http.Error(w, "policy ID is required", http.StatusBadRequest)
		return
	}

	// Remove policy using facade
	err := objstore.RemovePolicy(h.backend, id)
	if err != nil {
		if errors.Is(err, common.ErrPolicyNotFound) {
			http.Error(w, "policy not found", http.StatusNotFound)
			return
		}
		writeBackendError(ctx, w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]string{
		fieldMessage: "policy removed successfully",
		"id":         id,
	}); err != nil {
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// handleApplyPolicies handles POST requests to apply all lifecycle policies.
func (h *Handler) handleApplyPolicies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.writeTimeout)
	defer cancel()

	if err := h.refusePolicyRequest(w, r); err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	// The facade pages through the whole listing.
	result, err := objstore.ApplyPolicies(ctx, h.backend, policyrequest.ErrorLogger(ctx, h.logger))
	// A pass that left policies out returns a result next to its error. The text
	// of that error is the facade's own: the backend label and the policy IDs.
	// Any other error, also one that stopped the pass, keeps the generic text.
	if result != nil && errors.Is(err, common.ErrNotSupported) && !errors.Is(err, common.ErrUnavailable) {
		http.Error(w, err.Error(), http.StatusNotImplemented)
		return
	}
	if err != nil {
		writeBackendError(ctx, w, err)
		return
	}

	if result.PoliciesCount == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if err := json.NewEncoder(w).Encode(map[string]any{
			fieldMessage:        "no lifecycle policies to apply",
			"policies_count":    0,
			"objects_processed": 0,
		}); err != nil {
			h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]any{
		fieldMessage:        "lifecycle policies applied successfully",
		"policies_count":    result.PoliciesCount,
		"objects_processed": result.ObjectsProcessed,
	}); err != nil {
		h.logger.Error(r.Context(), "failed to encode response", adapters.Field{Key: fieldError, Value: err.Error()})
	}
}

// deriveActionResource maps an HTTP/3 request to a (action, resource) pair using
// the route taxonomy. Object operations use the object key as the resource;
// management operations use the resource category constants.
func deriveActionResource(r *http.Request) (action, resource string) {
	urlPath := r.URL.Path
	method := r.Method

	switch {
	case strings.HasPrefix(urlPath, "/metadata/"):
		key := path.Clean(strings.TrimPrefix(urlPath, "/metadata/"))
		return adapters.ActionRead, key
	case strings.HasPrefix(urlPath, "/replication"):
		return adapters.ActionAdmin, adapters.ResourceReplication
	case strings.HasPrefix(urlPath, "/policies"):
		return adapters.ActionAdmin, adapters.ResourcePolicy
	case urlPath == "/archive":
		return adapters.ActionAdmin, adapters.ResourcePolicy
	case urlPath == "/objects":
		return adapters.ActionList, ""
	case strings.HasPrefix(urlPath, "/objects/"):
		key := path.Clean(strings.TrimPrefix(urlPath, "/objects/"))
		// exists check is a GET with the exists query parameter.
		if method == http.MethodGet && r.URL.Query().Get("exists") != "" {
			return adapters.ActionRead, key
		}
		switch method {
		case http.MethodPut:
			return adapters.ActionWrite, key
		case http.MethodPatch:
			return adapters.ActionWrite, key
		case http.MethodDelete:
			return adapters.ActionDelete, key
		default:
			return adapters.ActionRead, key
		}
	default:
		return adapters.ActionRead, urlPath
	}
}

// createArchiver creates an archiver from factory based on destination type
func createArchiver(destinationType string, settings map[string]string, opts factory.WireOptions) (common.Archiver, error) {
	return factory.NewArchiverFromWireOpts(destinationType, settings, opts)
}
