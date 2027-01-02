# Server Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Five servers expose the `pkg/objstore` facade. Keys, flags and defaults are in [README.md](README.md).

| Server | Package | Transport | TLS |
|---|---|---|---|
| gRPC | `pkg/server/grpc` | Protocol Buffers over HTTP/2 | Optional |
| REST | `pkg/server/rest` | JSON and raw object bodies over HTTP | Optional |
| QUIC | `pkg/server/quic` | HTTP/3 | Required, TLS 1.3 |
| MCP | `pkg/server/mcp` | JSON-RPC 2.0 over stdio or HTTP | Optional over HTTP |
| Unix socket | `pkg/server/unix` | JSON-RPC over a local socket | None |

`objstore-server` runs any combination in one process. `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server` and `objstore-mcp-server` each run one. The Unix socket server has no binary of its own.

## Facade integration

Initialize the facade before a server starts. Only the first `Initialize` call in a process takes effect; every later call returns the result of the first. The gRPC, QUIC, MCP and Unix socket servers serve one facade backend, the default one unless their options name another. The REST server has no such option.

If you register several backends, always set the backend name in the options of each gRPC, QUIC, MCP and Unix socket server. The REST server has no such option: `rest.ServerConfig` has no backend field. Run it in a process that registers only the backend it serves. The shipped binaries register only `default`.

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
- **REST**: routes in [API](api.md#capabilities-by-transport); schema in [objstore.yaml](../../api/openapi/objstore.yaml).
- **MCP**: 19 tools, listed in [API](api.md#capabilities-by-transport), and stored objects as resources.

## Cross-cutting behavior

| Concern | Behavior |
|---|---|
| Authentication | `adapters.Authenticator`: none, bearer token (caller-supplied validation), mutual TLS, or a composite of several. The Unix server identifies the peer by its socket credentials on Linux. |
| Authorization | `adapters.Authorizer`: allow all, or role-based (`NewRBACAuthorizer`). |
| Rate limiting | Off by default; per server or per client. |
| Audit | On by default in the binaries ([Audit](../audit/architecture.md)). |
| Metrics | Prometheus metrics of every transport in the process, served only by REST at `/metrics`. The path passes through the configured authentication and authorization unless `rest.metrics_public` is `true`; without an `auth` section they allow every request. |
| Errors | `common.Classify` maps an error to one `common.ErrorCode`, which `pkg/server/errors` renders as the HTTP, gRPC or JSON-RPC status. |

The binaries configure mutual TLS and roles through the `auth.*` keys: [auth.md](../configuration/auth.md). Client-named `local` archive destinations and `local` replication backends are refused unless the operator allows them, because they name paths on the server.

## Shutdown

On `SIGINT` or `SIGTERM` a server stops accepting requests and waits for those in flight:

| Binary | Longest wait |
|---|---|
| `objstore-server` | 30 seconds for all its transports together |
| `objstore-rest-server` | 30 seconds |
| `objstore-quic-server` | 10 seconds |
| `objstore-grpc-server` | None: until the last call ends |
| `objstore-mcp-server` over HTTP | None: until the last request ends |
| `objstore-mcp-server` over stdio | None: until the client closes standard input |

The Unix socket server waits until every open connection is closed. `objstore-server` stops its transports in order: gRPC, REST, QUIC, then MCP and the Unix socket, so a later one still accepts requests while an earlier one drains. A listener that cannot start stops the whole process the same way; a QUIC listener that fails after it has started is only logged.

## Configuration

The server binaries share one configuration layer, `internal/serverconfig`, so a setting means the same thing on every binary. Each binary binds only the flags for the transports it serves.

1. The binary builds a defaults `Config` (the transport packages' own `Default*` values, with the TCP and UDP listeners moved to loopback).
2. `Load` registers the binary's flags, parses the arguments, reads the optional YAML file and the environment, and merges the layers.
3. The merged `Config` is validated; all invalid values are reported at once.
4. `objstore-server` starts each enabled transport from its section of the `Config`. A single-transport binary always starts its own transport; its `enabled` key does not turn it off.

Servers read configuration once at startup. Changing a setting needs a restart. Lifecycle and replication policies are runtime data managed through the API, not startup configuration.

### Decisions

| Chosen | Rejected | Reason |
|---|---|---|
| One shared loader for all server binaries | A parser per binary | Divergent precedence and key names between binaries. |
| Flag overrides lower layers only when set on the command line | Flag defaults always win | A flag default would mask the environment and file. |
| Unknown file keys are an error | Ignore unknown keys | A misspelled key would silently run on defaults. |
| REST and MCP TLS and the client CA are file and environment keys without a flag, roles and identities are file keys only; custom auth adapters and most timeouts are Go options only | Expose every option as a flag | The flag surface stays small; embedders get the full set. |

### Trust boundaries

- Cloud credentials come from the provider's default credential chain or a `common.Credentials` handle, not committed files. The chain covers `s3`, `gcs` and the `glacier` archive destination. Azure storage has no such chain: it needs an account key in a handle, so replication from or to `azure` needs a Go program that sets a `replication.CredentialProvider`. Credentials are never logged or stored in object metadata.
- A configured TLS key pair that cannot be loaded stops the server. A transport never falls back to plaintext.

### Does not do

- No backend settings beyond `path`: a server binary cannot be given a bucket or an account name, so it serves `local` and `memory` only.
- No hot reload.
- No remote configuration source; the file is local.
- The server loader does not read `OBJECTSTORE_*` and the CLI does not read `OBJSTORE_*`.
