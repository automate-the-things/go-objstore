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

## Puts and the overwrite permission

Each put path asks the authorizer that granted `write` one more question, whether the caller holds `overwrite`, and picks the facade call by the answer. No server checks whether the key exists.

- **gRPC**: `AuthorizationUnaryInterceptor` and `AuthorizationStreamInterceptor` hand their authorizer to the handler, so a policy an application installs with them also decides about `overwrite`. With such a policy next to the server's own authorizer, both must allow the overwrite.
- **REST**: each `AuthorizationMiddleware` hands its authorizer and the principal it checked to the handler. A router with more than one of them replaces an object only when every one allows the overwrite.
- **MCP**: `mcp.NewHTTPHandler` authenticates and authorizes each request itself, mounted by `Server.Start` or by an application. A request without a principal is refused. Only stdio without `EnforceStdioAuthz` skips the question. A put by a direct call of `Server.CallTool` has passed no gate, so it is always asked for `write` and `overwrite`: as the anonymous principal, or as the principal of the MCP request its context comes from. The handlers tell the put as an argument, not in the context, that their gate decided.

The answer picks the call:

- With `write` and `overwrite`, or without authorization: `objstore.PutWithMetadata` or `objstore.PutWithContext`, which replace an object.
- With `write` only: `objstore.PutIfAbsent`, one atomic create in the backend (`common.ConditionalPutter`). The backend decides, so the rule also holds between server processes and between two backend names for one directory.

A caller with `write` only gets these refusals:

| Transport | The key has an object | The backend has no atomic create |
|---|---|---|
| gRPC `Put`, `PutStream` | `AlreadyExists` | `Unimplemented` |
| REST, QUIC | `409` | `501` |
| MCP, Unix socket | `-32005` | `-32006` |

- A server never falls back to an existence check and a plain put. It logs a refusal for a missing atomic create with the backend's name.
- For a backend without `ConditionalPutter`, that refusal does not wait for a streamed body (`PutStream`, QUIC, a REST raw body). A REST form upload and the unary transports have received the body by then.
- The `local` backend on a file system without hard links has the call, and finds out only when it links the staged body. The refusal then comes after the whole body, on every transport.
- An "already exists" answer on `PutStream` can arrive before the client has sent the whole body.

Which backends have the call: [auth.md](../configuration/auth.md#actions).

## Shutdown

On `SIGINT` or `SIGTERM` the combined server stops its transports and allows 30 seconds for requests in flight.
