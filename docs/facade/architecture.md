# Facade: Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

How applications consume go-objstore: as a Go library, through the `objstore` CLI, or through a server binary. The contract is in [engineering.md](engineering.md).

## Shape

| Mode | Entry point | Use when |
|---|---|---|
| Library facade | `pkg/objstore` (`Initialize`, `Put`, `Get`, ...) | The application owns the process and wants one validated entry point over named backends. |
| Backend factory | `factory.NewStorage(type, settings, creds)` | The application wants a `common.Storage` directly, or builds its own facade `Backends` map. |
| CLI | `cmd/objstore` | Scripts and operators. |
| Servers | `objstore-server` and the single-transport binaries | Other processes reach storage over gRPC, REST, QUIC, MCP or a Unix socket. |
| C API | [C library](../c-client/README.md) | C/C++ callers. |

Every mode ends at the same `common.Storage` interface, so a backend behaves the same behind every entry point.

## Data flow

1. The caller supplies a key, or a `backend:key` reference naming a backend (a bare key uses the default backend).
2. The facade validates the key, prefix or backend name (`validation` package) before any backend call.
3. The facade resolves the backend and calls its `common.Storage` method.
4. The backend talks to its store (memory, local filesystem, S3 or an S3-compatible endpoint, GCS, Azure Blob); see [Storage backends](../backends/README.md).

The facade is a process-wide singleton guarded by a mutex; `Initialize` runs once, `Reset` clears it for tests.

## Decisions

| Chosen | Rejected | Reason |
|---|---|---|
| Facade over named backends with `backend:key` references | Callers hold backends and route themselves | One place validates input and routes; applications stay backend-agnostic. |
| Validation in the facade | Validation only in the backends | One rule for keys, prefixes and backend names, applied before a backend is called. Each backend also checks the key itself. A `common.Storage` from `Backend` or `DefaultBackend` skips the facade's checks. |
| Factory remains public | Facade only | Embedders such as servers and tests need a bare `common.Storage`. |

## Trust boundaries

Cloud credentials come from the provider's default credential chain or a `common.Credentials` handle, never from settings, and are never logged or stored in object metadata. The chain covers `s3`, `gcs` and `glacier`. Azure storage has no such chain: `azure` and `azurearchive` need an account key in a handle, and replication from or to `azure` needs a `replication.CredentialProvider` that supplies it. Server transports add their own authentication; see [Server authentication](../configuration/auth.md).

## Does not do

- No cross-backend transactions.
- No runtime configuration reload.
