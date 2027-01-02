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
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/server/metrics"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// MetricsCollector holds metrics for the gRPC server.
type MetricsCollector struct {
	// Request counters
	totalRequests      atomic.Uint64
	successfulRequests atomic.Uint64
	failedRequests     atomic.Uint64

	// Latency tracking
	totalLatencyNanos atomic.Uint64
	requestCount      atomic.Uint64

	// Active connections
	activeStreams atomic.Int32
}

// NewMetricsCollector creates a new metrics collector.
func NewMetricsCollector() *MetricsCollector {
	return &MetricsCollector{}
}

// GetMetrics returns the current metrics.
func (m *MetricsCollector) GetMetrics() map[string]any {
	totalReq := m.totalRequests.Load()
	totalLatency := m.totalLatencyNanos.Load()
	reqCount := m.requestCount.Load()

	var avgLatencyMs float64
	if reqCount > 0 {
		avgLatencyMs = float64(totalLatency) / float64(reqCount) / 1e6
	}

	return map[string]any{
		"total_requests":      totalReq,
		"successful_requests": m.successfulRequests.Load(),
		"failed_requests":     m.failedRequests.Load(),
		"active_streams":      m.activeStreams.Load(),
		"avg_latency_ms":      avgLatencyMs,
	}
}

// LoggingUnaryInterceptor logs unary RPC calls using the logger adapter.
func LoggingUnaryInterceptor(logger adapters.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		start := time.Now()

		logger.Debug(ctx, "gRPC request started",
			adapters.Field{Key: fieldMethod, Value: info.FullMethod},
		)

		resp, err := handler(ctx, req)

		duration := time.Since(start)
		fields := []adapters.Field{
			{Key: fieldMethod, Value: info.FullMethod},
			{Key: "duration", Value: duration.String()},
		}

		if err != nil {
			fields = append(fields, adapters.Field{Key: fieldError, Value: err.Error()})
			logger.Error(ctx, "gRPC request failed", fields...)
		} else {
			logger.Info(ctx, "gRPC request completed", fields...)
		}

		return resp, err
	}
}

// LoggingStreamInterceptor logs stream RPC calls using the logger adapter.
func LoggingStreamInterceptor(logger adapters.Logger) grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		start := time.Now()

		logger.Debug(ss.Context(), "gRPC stream started",
			adapters.Field{Key: fieldMethod, Value: info.FullMethod},
		)

		err := handler(srv, ss)

		duration := time.Since(start)
		fields := []adapters.Field{
			{Key: fieldMethod, Value: info.FullMethod},
			{Key: "duration", Value: duration.String()},
		}

		if err != nil {
			fields = append(fields, adapters.Field{Key: fieldError, Value: err.Error()})
			logger.Error(ss.Context(), "gRPC stream failed", fields...)
		} else {
			logger.Info(ss.Context(), "gRPC stream completed", fields...)
		}

		return err
	}
}

// MetricsUnaryInterceptor collects metrics for unary RPC calls.
func MetricsUnaryInterceptor(collector *MetricsCollector) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		start := time.Now()

		collector.totalRequests.Add(1)

		resp, err := handler(ctx, req)

		duration := time.Since(start)
		// Safe conversion with overflow check
		nanos := duration.Nanoseconds()
		if nanos >= 0 {
			collector.totalLatencyNanos.Add(uint64(nanos))
		}
		collector.requestCount.Add(1)

		if err != nil {
			collector.failedRequests.Add(1)
		} else {
			collector.successfulRequests.Add(1)
		}

		metrics.Default.RecordRequest(metrics.TransportGRPC, status.Code(err).String(), duration)

		return resp, err
	}
}

// MetricsStreamInterceptor collects metrics for stream RPC calls.
func MetricsStreamInterceptor(collector *MetricsCollector) grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		start := time.Now()

		collector.totalRequests.Add(1)
		collector.activeStreams.Add(1)
		defer collector.activeStreams.Add(-1)

		err := handler(srv, ss)

		duration := time.Since(start)
		// Safe conversion with overflow check
		nanos := duration.Nanoseconds()
		if nanos >= 0 {
			collector.totalLatencyNanos.Add(uint64(nanos))
		}
		collector.requestCount.Add(1)

		if err != nil {
			collector.failedRequests.Add(1)
		} else {
			collector.successfulRequests.Add(1)
		}

		return err
	}
}

// RecoveryUnaryInterceptor recovers from panics in unary RPC calls.
func RecoveryUnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "[gRPC] Panic recovered",
					slog.String("method", info.FullMethod),
					slog.Any("panic", r))
				err = status.Errorf(codes.Internal, "internal server error: %v", r)
			}
		}()

		return handler(ctx, req)
	}
}

// RecoveryStreamInterceptor recovers from panics in stream RPC calls.
func RecoveryStreamInterceptor() grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) (err error) {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ss.Context(), "[gRPC Stream] Panic recovered",
					slog.String("method", info.FullMethod),
					slog.Any("panic", r))
				err = status.Errorf(codes.Internal, "internal server error: %v", r)
			}
		}()

		return handler(srv, ss)
	}
}

// ChainUnaryInterceptors chains multiple unary interceptors.
func ChainUnaryInterceptors(interceptors ...grpc.UnaryServerInterceptor) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		// Build the chain from right to left
		currentHandler := handler
		for i := len(interceptors) - 1; i >= 0; i-- {
			interceptor := interceptors[i]
			next := currentHandler
			currentHandler = func(currentCtx context.Context, currentReq any) (any, error) {
				return interceptor(currentCtx, currentReq, info, next)
			}
		}
		return currentHandler(ctx, req)
	}
}

// ChainStreamInterceptors chains multiple stream interceptors.
func ChainStreamInterceptors(interceptors ...grpc.StreamServerInterceptor) grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		// Build the chain from right to left
		currentHandler := handler
		for i := len(interceptors) - 1; i >= 0; i-- {
			interceptor := interceptors[i]
			next := currentHandler
			currentHandler = func(currentSrv any, currentSS grpc.ServerStream) error {
				return interceptor(currentSrv, currentSS, info, next)
			}
		}
		return currentHandler(srv, ss)
	}
}

// AuthenticationUnaryInterceptor authenticates unary RPC calls.
func AuthenticationUnaryInterceptor(authenticator adapters.Authenticator, logger adapters.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		// Extract metadata from context
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			md = metadata.MD{}
		}

		// Try metadata-based authentication first
		principal, err := authenticator.AuthenticateGRPC(ctx, md)

		// If metadata auth fails, try mTLS authentication via peer TLS credentials.
		if err != nil {
			if p, ok := peer.FromContext(ctx); ok && p.AuthInfo != nil {
				if tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo); ok {
					logger.Debug(ctx, "Attempting mTLS authentication",
						adapters.Field{Key: fieldMethod, Value: info.FullMethod},
					)
					// Pass the real connection state so authenticators see
					// VerifiedChains alongside PeerCertificates.
					principal, err = authenticator.AuthenticateMTLS(ctx, &tlsInfo.State)
				}
			}
		}

		if err != nil {
			logger.Warn(ctx, "Authentication failed",
				adapters.Field{Key: fieldMethod, Value: info.FullMethod},
				adapters.Field{Key: fieldError, Value: err.Error()},
			)
			return nil, status.Error(codes.Unauthenticated, "authentication failed")
		}

		// Add principal to context for downstream handlers.
		// Store under both the local typed key (used by gRPC authorization/handlers)
		// and the shared adapters key (used by the audit interceptor).
		ctx = context.WithValue(ctx, principalContextKey, *principal)
		ctx = context.WithValue(ctx, adapters.PrincipalContextKey{}, principal)

		return handler(ctx, req)
	}
}

// AuthenticationStreamInterceptor authenticates stream RPC calls.
func AuthenticationStreamInterceptor(authenticator adapters.Authenticator, logger adapters.Logger) grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx := ss.Context()

		// Extract metadata from context
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			md = metadata.MD{}
		}

		// Try metadata-based authentication first
		principal, err := authenticator.AuthenticateGRPC(ctx, md)

		// If metadata auth fails, try mTLS authentication via peer TLS credentials.
		if err != nil {
			if p, ok := peer.FromContext(ctx); ok && p.AuthInfo != nil {
				if tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo); ok {
					logger.Debug(ctx, "Attempting mTLS authentication for stream",
						adapters.Field{Key: fieldMethod, Value: info.FullMethod},
					)
					// Pass the real connection state so authenticators see
					// VerifiedChains alongside PeerCertificates.
					principal, err = authenticator.AuthenticateMTLS(ctx, &tlsInfo.State)
				}
			}
		}

		if err != nil {
			logger.Warn(ctx, "Stream authentication failed",
				adapters.Field{Key: fieldMethod, Value: info.FullMethod},
				adapters.Field{Key: fieldError, Value: err.Error()},
			)
			return status.Error(codes.Unauthenticated, "authentication failed")
		}

		// Add principal to context for downstream handlers.
		// Store under both the local typed key (used by gRPC authorization/handlers)
		// and the shared adapters key (used by the audit interceptor).
		ctx = context.WithValue(ctx, principalContextKey, *principal)
		ctx = context.WithValue(ctx, adapters.PrincipalContextKey{}, principal)

		// Create a wrapped server stream with the updated context
		wrappedStream := &wrappedServerStream{
			ServerStream: ss,
			ctx:          ctx,
		}
		return handler(srv, wrappedStream)
	}
}

// resourceObject is the resource category used for object-level gRPC operations
// where the object key is carried inside the request body and is not readily
// available in the interceptor.
const resourceObject = "object"

// methodActions maps a gRPC method short name (the trailing segment of
// FullMethod) to its required action and resource category per the standard
// taxonomy. Methods not present here are treated as admin by default (deny-safe).
var methodActions = map[string]struct {
	action   string
	resource string
}{
	"Get":                     {adapters.ActionRead, resourceObject},
	"GetMetadata":             {adapters.ActionRead, resourceObject},
	"Exists":                  {adapters.ActionRead, resourceObject},
	"Put":                     {adapters.ActionWrite, resourceObject},
	"PutStream":               {adapters.ActionWrite, resourceObject},
	"UpdateMetadata":          {adapters.ActionWrite, resourceObject},
	"Delete":                  {adapters.ActionDelete, resourceObject},
	"List":                    {adapters.ActionList, resourceObject},
	"Archive":                 {adapters.ActionAdmin, resourceObject},
	"AddPolicy":               {adapters.ActionAdmin, adapters.ResourcePolicy},
	"RemovePolicy":            {adapters.ActionAdmin, adapters.ResourcePolicy},
	"GetPolicies":             {adapters.ActionAdmin, adapters.ResourcePolicy},
	"ApplyPolicies":           {adapters.ActionAdmin, adapters.ResourcePolicy},
	"AddReplicationPolicy":    {adapters.ActionAdmin, adapters.ResourceReplication},
	"RemoveReplicationPolicy": {adapters.ActionAdmin, adapters.ResourceReplication},
	"GetReplicationPolicies":  {adapters.ActionAdmin, adapters.ResourceReplication},
	"GetReplicationPolicy":    {adapters.ActionAdmin, adapters.ResourceReplication},
	"TriggerReplication":      {adapters.ActionAdmin, adapters.ResourceReplication},
	"GetReplicationStatus":    {adapters.ActionAdmin, adapters.ResourceReplication},
}

// isPublicAuthzMethod reports whether the gRPC method is exempt from
// authorization: the standard grpc.health.v1.Health service and the two
// server reflection services, each matched by its full service name so no
// other method in their packages is exempt.
func isPublicAuthzMethod(fullMethod string) bool {
	return strings.HasPrefix(fullMethod, "/grpc.health.v1.Health/") ||
		strings.HasPrefix(fullMethod, "/grpc.reflection.v1.ServerReflection/") ||
		strings.HasPrefix(fullMethod, "/grpc.reflection.v1alpha.ServerReflection/")
}

// isAnyPrincipalMethod reports whether fullMethod is open to every
// authenticated principal, whatever its roles. Only the objstore Health RPC
// qualifies, matched by its exact full method name (#239).
func isAnyPrincipalMethod(fullMethod string) bool {
	return fullMethod == objstorepb.ObjectStore_Health_FullMethodName
}

// actionForMethod derives the (action, resource) pair for a gRPC FullMethod.
func actionForMethod(fullMethod string) (action, resource string) {
	short := fullMethod
	if idx := strings.LastIndex(fullMethod, "/"); idx >= 0 {
		short = fullMethod[idx+1:]
	}
	if m, ok := methodActions[short]; ok {
		return m.action, m.resource
	}
	// Unknown methods require admin (deny-safe under restrictive authorizers).
	return adapters.ActionAdmin, resourceObject
}

// principalFromContext extracts the authenticated principal stored by the
// authentication interceptor.
func principalFromContext(ctx context.Context) *adapters.Principal {
	if p, ok := ctx.Value(principalContextKey).(adapters.Principal); ok {
		return &p
	}
	return nil
}

// AuthorizationUnaryInterceptor enforces authorization on unary RPC calls. It
// must run after AuthenticationUnaryInterceptor so the principal is in context.
// Health and reflection methods are skipped. On denial it returns
// codes.PermissionDenied. The default authorizer (NoOpAuthorizer) allows all.
// It also hands authorizer to the handler: Put and UpdateMetadata ask it for the
// overwrite permission, so a policy installed with this interceptor covers that
// too.
func AuthorizationUnaryInterceptor(authorizer adapters.Authorizer, logger adapters.Logger) grpc.UnaryServerInterceptor {
	return authorizationUnaryInterceptor(nil, authorizer, logger)
}

// authorizationUnaryInterceptor is AuthorizationUnaryInterceptor with the server
// that installs it as its own, or nil. The grant names that server, so its
// handlers do not ask authorizer about the write again.
func authorizationUnaryInterceptor(owner *Server, authorizer adapters.Authorizer, logger adapters.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		if isPublicAuthzMethod(info.FullMethod) {
			return handler(ctx, req)
		}

		principal := principalFromContext(ctx)
		if principal == nil {
			return nil, status.Error(codes.PermissionDenied, "authorization denied")
		}
		if isAnyPrincipalMethod(info.FullMethod) {
			return handler(ctx, req)
		}

		action, resource := actionForMethod(info.FullMethod)
		if err := authorizer.Authorize(ctx, principal, action, resource); err != nil {
			logger.Warn(ctx, "Authorization denied",
				adapters.Field{Key: fieldMethod, Value: info.FullMethod},
				adapters.Field{Key: fieldError, Value: err.Error()},
			)
			return nil, status.Error(codes.PermissionDenied, "authorization denied")
		}

		return handler(addAuthzGrant(ctx, authzGrant{
			owner: owner, authorizer: authorizer, principal: principal, action: action, resource: resource,
		}), req)
	}
}

// AuthorizationStreamInterceptor enforces authorization on stream RPC calls. It
// must run after AuthenticationStreamInterceptor. Behavior matches the unary
// variant.
func AuthorizationStreamInterceptor(authorizer adapters.Authorizer, logger adapters.Logger) grpc.StreamServerInterceptor {
	return authorizationStreamInterceptor(nil, authorizer, logger)
}

// authorizationStreamInterceptor is AuthorizationStreamInterceptor with the
// server that installs it as its own, or nil, as in authorizationUnaryInterceptor.
func authorizationStreamInterceptor(owner *Server, authorizer adapters.Authorizer, logger adapters.Logger) grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		if isPublicAuthzMethod(info.FullMethod) {
			return handler(srv, ss)
		}

		ctx := ss.Context()
		principal := principalFromContext(ctx)
		if principal == nil {
			return status.Error(codes.PermissionDenied, "authorization denied")
		}
		if isAnyPrincipalMethod(info.FullMethod) {
			return handler(srv, ss)
		}

		action, resource := actionForMethod(info.FullMethod)
		if err := authorizer.Authorize(ctx, principal, action, resource); err != nil {
			logger.Warn(ctx, "Authorization denied",
				adapters.Field{Key: fieldMethod, Value: info.FullMethod},
				adapters.Field{Key: fieldError, Value: err.Error()},
			)
			return status.Error(codes.PermissionDenied, "authorization denied")
		}

		return handler(srv, &wrappedServerStream{ServerStream: ss, ctx: addAuthzGrant(ctx, authzGrant{
			owner: owner, authorizer: authorizer, principal: principal, action: action, resource: resource,
		})})
	}
}

// wrappedServerStream wraps a grpc.ServerStream to override the context.
type wrappedServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

// Context returns the wrapped context.
func (w *wrappedServerStream) Context() context.Context {
	return w.ctx
}
