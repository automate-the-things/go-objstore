# Server Middleware

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Package `middleware` holds the request handling that the servers in `pkg/server/*` share: rate limiting, request IDs and security headers. The servers turn each part on from their own options; an application needs this package for the configuration types and to read the request ID.

## Rate limiting (`ratelimit.go`, `http.go`)

`NewRateLimiter(config, logger)` returns a token-bucket `RateLimiter` (`golang.org/x/time/rate`). Rate limiting is off by default in every server.

| `RateLimitConfig` field | Default | Meaning |
|---|---|---|
| `RequestsPerSecond` | 100 | Requests allowed per second |
| `Burst` | 200 | Largest burst; 0 refuses every request |
| `PerIP` | `false` | `true` gives each client its own limit on REST, gRPC, QUIC and the Unix socket, `false` is one limit for all clients |

The defaults are `DefaultRateLimitConfig()`. A configuration you build yourself is used as it is: a field left at 0 is 0, not the default.

| Method | Use |
|---|---|
| `GinMiddleware()` | REST. The client address is gin's `ClientIP()`, which reads forwarding headers only from the proxies in `restserver.ServerConfig.TrustedProxies` (default: none). |
| `HTTPMiddleware(next)` | QUIC and MCP over HTTP. The client address is the peer address. |
| `UnaryInterceptor()`, `StreamInterceptor()` | gRPC. The client address is the peer address. A stream counts as one request. |
| `AllowKey(key)` | Any other transport; the caller chooses the key. The Unix socket server uses the peer's user, MCP over stdio one key for all requests. |
| `Stop()` | Ends the goroutine that removes the limits of clients idle for 5 minutes. The servers call it at shutdown. |

`RateLimitMiddleware`, `RateLimitUnaryInterceptor` and `RateLimitStreamInterceptor` are deprecated. They give no way to call `Stop`.

A refused request gets:

| Transport | Answer |
|---|---|
| REST | `429`, JSON body `{"error", "message"}` |
| QUIC, MCP over HTTP | `429`, plain text body; MCP can also answer HTTP `200` with JSON-RPC error `-32029` |
| gRPC | `ResourceExhausted` |
| Unix socket, MCP over stdio | JSON-RPC error `-32029`, `rate limit exceeded` |

The `429` answers carry `Retry-After: 1`, `X-RateLimit-Limit` and `X-RateLimit-Burst`.

## Request IDs (`requestid.go`, `http.go`)

Every request gets an ID, 32 hexadecimal characters from `crypto/rand`. REST, gRPC and QUIC servers have an option that turns this off. A client may send its own in the `X-Request-ID` header (`x-request-id` metadata on gRPC). It is kept when it has 1 to 128 characters from `A-Z a-z 0-9 . _ -`; any other value is replaced with a new ID. The answer carries the ID in the same header.

| Function | Use |
|---|---|
| `RequestIDMiddleware()` | REST |
| `RequestIDHTTPMiddleware(next)` | QUIC and MCP over HTTP |
| `RequestIDUnaryInterceptor()`, `RequestIDStreamInterceptor()` | gRPC |
| `EnsureRequestID(ctx)` | Transports without headers: returns the context with an ID, and the ID |
| `GetRequestIDFromGinContext(c)`, `GetRequestIDFromContext(ctx)` | Read the ID; an empty string when there is none |

`restserver.DefaultServerConfig()`, `grpcserver.DefaultServerOptions()` and `quicserver.DefaultOptions()` turn request IDs on.

## Security headers (`security.go`)

`SecurityHeadersMiddleware(config)` sets these headers on REST answers. An empty field sends no header. A `nil` configuration means `DefaultSecurityHeadersConfig()`; in a configuration you build yourself, a field you leave out is empty, so start from the defaults.

| `SecurityHeadersConfig` field | Header | Default |
|---|---|---|
| `XContentTypeOptions` | `X-Content-Type-Options` | `nosniff` |
| `XFrameOptions` | `X-Frame-Options` | `DENY` |
| `XXSSProtection` | `X-XSS-Protection` | `1; mode=block` |
| `ContentSecurityPolicy` | `Content-Security-Policy` | `default-src 'self'` |
| `ReferrerPolicy` | `Referrer-Policy` | `strict-origin-when-cross-origin` |
| `PermissionsPolicy` | `Permissions-Policy` | empty |
| `EnableHSTS` | `Strict-Transport-Security` | `false` |
| `HSTSMaxAge`, `HSTSIncludeSubdomains`, `HSTSPreload` | parts of `Strict-Transport-Security` | 31536000, `true`, `false` |

`Strict-Transport-Security` is sent only when `EnableHSTS` is set and the request came over TLS to this server.

## Order

| Step | REST | gRPC |
|---|---|---|
| 1 | Recovery | Recovery |
| 2 | Error handling | Request ID, if enabled |
| 3 | Metrics | Rate limit, if enabled |
| 4 | Request ID, if enabled | Audit, if enabled |
| 5 | Rate limit, if enabled | Authentication |
| 6 | Security headers, if enabled | Authorization |
| 7 | CORS, if enabled | Logging, if enabled |
| 8 | Audit, if enabled | Metrics, if enabled |
| 9 | Authentication | Custom interceptors |
| 10 | Authorization | |
| 11 | Logging, if enabled | |
| 12 | Request size limit, if set | |

## Configuration

Initialize the `pkg/objstore` facade first; see [Servers: Engineering](../../../docs/servers/engineering.md#embedding).

```go
import (
    grpcserver "github.com/jeremyhahn/go-objstore/pkg/server/grpc"
    "github.com/jeremyhahn/go-objstore/pkg/server/middleware"
    restserver "github.com/jeremyhahn/go-objstore/pkg/server/rest"
)

limit := &middleware.RateLimitConfig{
    RequestsPerSecond: 100,
    Burst:             200,
    PerIP:             true,
}

headers := middleware.DefaultSecurityHeadersConfig()
headers.EnableHSTS = true // sent over TLS only

config := restserver.DefaultServerConfig()
config.EnableRateLimit = true
config.RateLimitConfig = limit
config.SecurityHeadersConfig = headers
restServer, err := restserver.NewServer(nil, config)

grpcServer, err := grpcserver.NewServer(
    grpcserver.WithRateLimit(true, limit),
)
```

The server binaries set the rate limit through `rate_limit.*`; see [Servers](../../../docs/servers/README.md#keys). They have no setting for request IDs or security headers.

## Tests

```bash
go test ./pkg/server/middleware/...
```
