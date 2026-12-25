# gRPC Server Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Two binaries serve gRPC: `objstore-grpc-server`, and `objstore-server`, which also serves REST, QUIC, MCP and the Unix socket. Keys and environment variables behind the flags: [servers.md](servers.md). Flags every server shares, and which backends a server can use: [README.md](README.md).

## Flags

| `objstore-grpc-server` | `objstore-server` | Default | Description |
|---|---|---|---|
| (always on) | `-grpc` | `true` | Enable the gRPC server |
| `-addr` | `-grpc-addr` | `127.0.0.1:50051` | Listen address; `0.0.0.0:50051` serves other machines |
| `-tls-cert` | `-grpc-tls-cert` | none | TLS certificate file |
| `-tls-key` | `-grpc-tls-key` | none | TLS key file |
| `-max-recv-msg-size` | `-grpc-max-recv-msg-size` | `33554432` (32 MiB) | Largest message accepted, in bytes |
| `-max-send-msg-size` | `-grpc-max-send-msg-size` | `10485760` (10 MiB) | Largest message sent, in bytes |

```bash
objstore-grpc-server -addr 0.0.0.0:50051 -path /var/lib/objstore \
  -tls-cert /etc/objstore/tls/server.crt -tls-key /etc/objstore/tls/server.key
```

- The certificate and key are set together. Without them the server listens in plaintext.
- Mutual TLS and roles are configured with the `auth.*` keys: [auth.md](auth.md).
- A message size below 1048576 (1 MiB) or above 2147483647 is a configuration error.
- The receive limit bounds a unary `Put`. `PutStream` uploads objects of any size, and `Get` streams 64 KiB chunks.

## Health and reflection

The standard health service (`grpc.health.v1.Health`) is always registered and reports `SERVING` for the server and for `objstore.ObjectStore`. Server reflection is off in the binaries.

```bash
grpc_health_probe -addr=localhost:50051
```

## Embedding

`grpcserver.NewServer` (`pkg/server/grpc`) serves the initialized `pkg/objstore` facade and takes `ServerOption` values. Its defaults differ from the binaries in one place: `grpcserver.DefaultServerOptions()` listens on `:50051`, every interface.

```go
server, err := grpcserver.NewServer(
    grpcserver.WithAddress("127.0.0.1:50051"),
    grpcserver.WithMaxReceiveMessageSize(32<<20),
    grpcserver.WithReflection(true),
    grpcserver.WithAuthenticator(authenticator), // adapters.Authenticator
    grpcserver.WithAuthorizer(authorizer),       // adapters.Authorizer
)
```
