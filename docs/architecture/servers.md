# Server Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Five servers expose the `pkg/objstore` facade. Flags and defaults are in the [configuration pages](../configuration/README.md).

| Server | Package | Transport | TLS |
|---|---|---|---|
| gRPC | `pkg/server/grpc` | Protocol Buffers over HTTP/2 | Optional |
| REST | `pkg/server/rest` | JSON and raw object bodies over HTTP | Optional |
| QUIC | `pkg/server/quic` | HTTP/3 | Required, TLS 1.3 |
| MCP | `pkg/server/mcp` | JSON-RPC 2.0 over stdio or HTTP | Optional over HTTP |
| Unix socket | `pkg/server/unix` | JSON-RPC over a local socket | None |

`objstore-server` runs any combination in one process. `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server` and `objstore-mcp-server` each run one. The Unix socket server has no binary of its own.

## Facade integration

Initialize the facade before a server starts. A server serves one facade backend, the default one unless its options name another.

```go
if err := objstore.Initialize(&objstore.FacadeConfig{
    BackendConfigs: map[string]objstore.BackendConfig{
        "default": {Type: "local", Settings: map[string]string{"path": "/data"}},
    },
    DefaultBackend: "default",
}); err != nil {
    return err
}

server, err := grpcserver.NewServer(
    grpcserver.WithAddress("127.0.0.1:50051"),
    grpcserver.WithBackend(""), // the default backend
)
if err != nil {
    return err
}
return server.Start()
```

The server binaries build the same configuration but pass only `path`, so they serve `local` and `memory`. Embed a server package to serve a cloud backend.

## Operations

Every server offers object, metadata, archive, lifecycle-policy, replication and health operations. No server exposes [buckets or multipart upload](../buckets/README.md).

- **gRPC**: 20 RPCs in [objstore.proto](../../api/proto/objstore.proto). `PutStream` streams from the client and `Get` streams to it; every other RPC is unary. The standard gRPC health service is always registered.
- **REST**: routes in [REST API Server Configuration](../configuration/rest-server.md#routes); schema in [objstore.yaml](../../api/openapi/objstore.yaml).
- **MCP**: 19 tools, listed in [MCP Server Configuration](../configuration/mcp-server.md#tools), and stored objects as resources.

## Cross-cutting behavior

| Concern | Behavior |
|---|---|
| Authentication | `adapters.Authenticator`: none, bearer token (caller-supplied validation), mutual TLS, or a composite of several. The Unix server identifies the peer by its socket credentials on Linux. |
| Authorization | `adapters.Authorizer`: allow all, or role-based (`NewRBACAuthorizer`). |
| Rate limiting | Off by default; per server or per client. |
| Audit | On by default in the binaries ([Audit](audit.md)). |
| Metrics | Prometheus metrics, served by REST at `/metrics`. |
| Errors | `objstore.Classify` maps an error to one code, which each server renders as its own status. |

The binaries configure mutual TLS and roles through the `auth.*` keys: [auth.md](../configuration/auth.md). Client-named `local` archive destinations and `local` replication backends are refused unless the operator allows them, because they name paths on the server.

## Shutdown

On `SIGINT` or `SIGTERM` the combined server stops its transports and allows 30 seconds for requests in flight.
