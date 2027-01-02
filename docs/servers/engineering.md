# Servers: Engineering

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Implementation contract for `internal/serverconfig`, and how to embed a server package. Design is in [architecture.md](architecture.md); the keys are in [README.md](README.md).

## Exported surface

| Symbol | File | Role |
|---|---|---|
| `Config` | `config.go` | Root struct: `GRPCConfig`, `RESTConfig`, `QUICConfig`, `MCPConfig`, `UnixConfig`, `RateLimitConfig`, `AuditConfig`, `ArchiveConfig`, `AuthConfig`, `ReplicationConfig`, plus backend and path. |
| `Defaults`, `RESTServerDefaults`, `QUICServerDefaults` | `config.go` | Defaults layers for the combined binary and the standalone REST and QUIC binaries. |
| `Config.RESTAddr`, `Config.MCPMode`, `Config.Validate` | `config.go` | Joined REST address (IPv6 literals bracketed), MCP mode, cross-field validation. |
| `Config.GRPCOptions`, `Config.RESTServerConfig`, `Config.QUICOptions`, `Config.MCPServerConfig`, `Config.UnixServerConfig` | `options.go` | Transport options built from the resolved `Config`. |
| `Config.Middleware`, `Config.RateLimitConfig`, `Config.AuditOutput`, `Config.GRPCTLSEnabled` | `options.go` | Shared rate limit and audit settings, and whether gRPC serves TLS. |
| `Config.Authorizer`, `Config.CertAuthenticator`, `AuthConfig.Enabled` | `auth.go` | Mutual TLS authenticator and role authorizer built from `auth.*`. |
| `UIDSubjectPrefix`, `AnonymousSubject`, `LoopbackHost`, `MinGRPCMessageSize`, `MaxGRPCMessageSize` | `auth.go`, `config.go` | Subject names used in `auth.*`, the default bind host, and the accepted gRPC message size range. |
| `Config.EnableReplication`, `Config.ReplicationPolicyPath` | `replication.go` | Turns replication on for the server's backend when `path` is set; the policy file path. |
| `Load(name, args, defaults, bind)` | `loader.go` | Resolves flags, environment and file into a validated `*Config`. |
| `BindFunc` | `loader.go` | Registers a binary's flags on a `flag.FlagSet`. |
| `EnvPrefix`, `EnvVar` | `loader.go` | `OBJSTORE` and key-to-variable mapping (upper case, `.` to `_`). |
| `BindServerFlags`, `BindGRPCServerFlags`, `BindRESTServerFlags`, `BindQUICServerFlags`, `BindMCPServerFlags` | `flags.go` | Per-binary flag sets. |

## Invariants

- Precedence is flags > environment > file > defaults, in every binary.
- A flag counts only when set on the command line.
- `-config` wins over `OBJSTORE_CONFIG`. A named file must exist; an absent file is an error, an unnamed one is not.
- Unknown keys and mistyped values are rejected before any transport starts.
- `Load` returns only a validated `Config`.

## Error semantics

| Error | Returned when |
|---|---|
| `*FlagError` | Command-line parse failure. |
| `*ConfigFileError` | The named file cannot be read or parsed. |
| `*DecodeError` | Unknown key or mistyped value. |
| `*InvalidSettingError` | A validation failure; several are joined so all are reported at once (port outside 0-65535, address not `host:port`, TLS certificate without key or key without certificate, MCP mode other than `stdio` or `http`, gRPC message size outside 1 MiB-2147483647, `local` backend without a path, inconsistent `auth` section). Without an `auth` section, `Validate` does not require a QUIC key pair or `self_signed`: with neither, it passes, the combined server logs a warning and skips QUIC, and the standalone QUIC server exits in `main`. |
| `*TLSCredentialsError` | `Config.GRPCOptions` cannot load the gRPC key pair and there is no `auth` section. |
| `flag.ErrHelp` | `-h` or `-help`, returned unwrapped. |

Except for `flag.ErrHelp`, the binary logs the error and stops. An error from `Load` stops it before any transport starts. In `objstore-server`, an error while a transport starts, such as `*TLSCredentialsError`, shuts down the whole server; other transports may have started by then.

## Configuration

Keys, environment variables, defaults and flags: [README.md](README.md). A commented template ships as `configs/objstore-server.yaml.example`; real `configs/*.yaml` files are git-ignored.

## Embedding

Each `pkg/server/*` package serves the initialized `pkg/objstore` facade. Embed one to serve a cloud backend, or to set what the binaries do not expose. The Unix socket server takes `unixserver.DefaultConfig()`.

### gRPC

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

### REST

| Setting | Value |
|---|---|
| Read, write, idle timeout | 60s, 60s, 120s |
| Request header timeout and size (fixed) | 10s, 1 MiB |
| Largest request body | 104857600 bytes (100 MiB) |
| CORS | On: every origin, no credentials |
| Security headers, request ID | On |
| Audit logging | On, JSON to standard output |
| Rate limiting, TLS | Off |

These are `restserver.DefaultServerConfig()` (`pkg/server/rest`), which embedders can change; its host is `0.0.0.0`.

```go
config := restserver.DefaultServerConfig()
config.Host = "127.0.0.1"
config.TLSConfig = &adapters.TLSConfig{
    Mode:           adapters.TLSModeServer,
    ServerCertFile: "/etc/objstore/tls/server.crt",
    ServerKeyFile:  "/etc/objstore/tls/server.key",
    MinVersion:     tls.VersionTLS13,
}
config.Authenticator = authenticator // adapters.Authenticator
config.Authorizer = authorizer       // adapters.Authorizer

server, err := restserver.NewServer(nil, config)
```

`Mode` is required: its zero value is `TLSModeDisabled`, which serves plaintext. `MinVersion`, `MaxVersion` and `CipherSuites` set the accepted protocol versions and ciphers; the server raises a lower `MinVersion` to TLS 1.2. For `TLSModeMutual` also set `ClientCAFile` and `ClientAuth: tls.RequireAndVerifyClientCert`: the zero `ClientAuth` asks for no client certificate. `adapters.NewTLSConfig()` sets that `ClientAuth` and TLS 1.2, but leaves `Mode` disabled.

`EnableRateLimit` and `RateLimitConfig` turn on rate limiting. `EnableAudit` and `AuditLogger` control audit logging. With `EnableAudit` false, the default `AuditLogger` still records authentication and authorization; set `AuditLogger` to `nil` to stop that too. The gRPC server takes the same limits through `grpcserver.WithRateLimit`.

The handlers serve the initialized `pkg/objstore` facade, so the storage argument may be `nil`.

### QUIC

| Setting | Value |
|---|---|
| Idle timeout, keep-alive | 60s, 30s |
| Bidirectional and unidirectional streams | 100 each |
| Stream receive window, initial and largest | 512 KiB, 6 MiB |
| Connection receive window, initial and largest | 1 MiB, 15 MiB |
| Path MTU discovery | On |
| 0-RTT, datagrams | Off |

These are `quicserver.DefaultOptions()` (`pkg/server/quic`). Embedders change them on `quicserver.Options` and call `quicserver.New`. Start from the defaults and set `TLSConfig` or `AdapterTLSConfig`: without TLS `New` returns an error. Set `IdleTimeout`, `MaxBiStreams`, `MaxUniStreams` and `EnableDatagrams` on `Options`; they replace the same settings in `QUICConfig`.

### MCP

`mcpserver.ServerConfig` (`pkg/server/mcp`) adds what the binaries do not expose:

| Field | Purpose |
|---|---|
| `Authenticator`, `Authorizer` | Custom adapters, enforced in HTTP mode |
| `EnforceStdioAuthz` | Enforce the authorizer in stdio mode too |
| `EnableRateLimit`, `RateLimitConfig` | Rate limiting, off by default; stdio mode shares one bucket |
| `EnableAudit`, `AuditLogger` | Audit logging, off by default |
| `MaxBodySize` | HTTP request body limit; 0 means 100 MiB |
| `AllowClientLocalArchiveDestinations` | Accept `local` archive destinations from clients, off by default |
| `ResourcePrefix` | Prefix of the listed resources |
| `Backend` | Facade backend to serve; empty is the default backend |

The HTTP timeouts are fixed: 10s for the request header, 60s to read, 60s to write, 120s idle.

### Authenticators and authorizers

`pkg/adapters` has implementations for the `Authenticator` and `Authorizer` options:

| Constructor | Behavior |
|---|---|
| `NewBearerTokenAuthenticator(validate)` | Passes the bearer token to your function |
| `NewMTLSAuthenticator(extract, roots)` | Passes the client certificate to your function. `roots` applies to gRPC only, so make the TLS layer verify the chain (`TLSModeMutual`) on every transport. `AuthenticateGRPC` always refuses; the gRPC server then uses `AuthenticateMTLS` on a TLS connection |
| `NewCompositeAuthenticator(authenticators...)` | Tries each in order; the first that accepts wins |
| `NewRBACAuthorizer(roles)` | Maps each role to its actions: `read`, `write`, `delete`, `list`, `admin`, or `*` for all |

## Test strategy

Unit tests live beside the code (`config_test.go`, `transport_test.go`, `errors_test.go`) and cover precedence, unknown keys, validation errors and the typed errors. Per-transport behavior is covered by the integration targets in the `Makefile`.

## Observability

Startup logs report the selected backend and storage path, each enabled transport with its listen address, the replication policy file location and backend initialization errors. Audit records go to standard output, or standard error when `mcp.mode` is `stdio`.
