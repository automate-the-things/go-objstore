# Audit logging

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Audit logging is split across two packages so that importing a storage backend
never links the server-side stacks.

| Package | Contents | Dependencies |
|---------|----------|--------------|
| `pkg/auditlog` | The contract: `AuditLogger`, `AuditEvent`, `EventType` and its constants, `Result` and its constants, and the no-op default (`NoOpAuditLogger`, `NewNoOpAuditLogger`). | Standard library and `pkg/adapters` only. |
| `pkg/audit` | The implementation: the slog-backed `DefaultAuditLogger` (`NewAuditLogger`, `NewDefaultAuditLogger`, `Config`, `OutputFormat`), the gin middleware, the gRPC interceptors, the `net/http` middleware and `LogRPC`. | gin, gRPC, uuid and `pkg/server/middleware`. |

## Events

| Subject | Event types |
|---|---|
| Authentication | `AUTH_SUCCESS`, `AUTH_FAILURE` |
| Objects | `OBJECT_CREATED`, `OBJECT_DELETED`, `OBJECT_ACCESSED`, `OBJECT_METADATA_UPDATED`, `OBJECT_ARCHIVED`, `LIST_OBJECTS` |
| Buckets | `BUCKET_CREATED`, `BUCKET_DELETED` |
| Policies | `POLICY_CHANGED` |

`BUCKET_CREATED` is defined for applications that embed the library; nothing in
go-objstore records it. `AUTH_SUCCESS` and `AUTH_FAILURE` are recorded by the
REST server, one for each request that needs authentication and in addition to
the record of the request. A request that the authorizer refuses has both: its
`AUTH_FAILURE` gives the reason `authorization denied: ...`. The other servers
record a refused request as an event with the result `FAILURE`.

Each server records one event per request. REST, gRPC, QUIC and MCP HTTP leave
out health checks and, over HTTP, `/metrics` and `/ping`; Unix and MCP stdio
record every call, but Unix records no request that it cannot parse. The rate
limiter of the REST, gRPC, QUIC and MCP HTTP servers runs first, so a request it
refuses is not recorded; on Unix and MCP stdio it is recorded as a `FAILURE`.
Over HTTP the result is `FAILURE` from status 400 up.

The event type of that record comes from the HTTP method and path or the RPC
name, so it is a coarse class: a `POST` is `OBJECT_CREATED`, also when it adds a
lifecycle policy. The `action` field holds
the HTTP method and path or the RPC name. Unix and MCP stdio put `unix` or
`mcp-stdio` before the method; for an MCP tool the method is `tools/call`,
without the name of the tool.

Some requests have a second record. The gRPC server writes one for a put, a
delete, an archive and a replication policy change or trigger; the REST server
does not, so only gRPC records `OBJECT_ARCHIVED`. The MCP
HTTP server writes one for each JSON-RPC call, with an `action` that starts with
`mcp-stdio`; a JSON-RPC error returned with status 200 is a `FAILURE` only there.

Replication uses its own event types: `replication_success`,
`replication_failed` and `replication_delete` from the engine, and names that
start with `REPLICATION_` from the gRPC server.

An `AuditLogger` has `LogEvent`, `LogAuthFailure`, `LogAuthSuccess`,
`LogObjectAccess`, `LogObjectMutation`, `LogPolicyChange`,
`SetLevel` and `GetLevel`.

## Settings

The server binaries enable auditing with `audit.enabled`
(`OBJSTORE_AUDIT_ENABLED`, `-audit`; default `true`). The records go to standard
output as JSON, one per line, or to standard error when the MCP mode is `stdio`.
With `audit.enabled` set to `false`, the REST server still writes its
`AUTH_SUCCESS` and `AUTH_FAILURE` records, and the gRPC server its
`REPLICATION_` records, always to standard output.

An application that embeds a server sets `EnableAudit` and `AuditLogger` in its
options. `EnableAudit` is `true` by default for REST and gRPC and `false` for
QUIC, MCP and Unix. With `EnableAudit` set and a nil `AuditLogger`, REST, MCP
and Unix write JSON to standard output; gRPC and QUIC record nothing,
except that QUIC `WithAudit(nil)` also creates that logger.

`audit.NewAuditLogger` takes an `audit.Config`. A nil `Config` means
`DefaultConfig()`:

| Field | `DefaultConfig()` | Meaning |
|---|---|---|
| `Enabled` | `true` | `false` discards every event. This is also the zero value, so start from `DefaultConfig()`. |
| `Format` | `FormatJSON` | `FormatJSON` or `FormatText`. Any other value gives JSON. |
| `Level` | `adapters.InfoLevel` | Returned by `GetLevel`. It does not filter events. |
| `Output` | `os.Stdout` | Any `io.Writer`; nil means standard output. |
| `IncludeMetadata` | `true` | Writes the `Metadata` map of the event as the `metadata` field. |

`LogEvent` of this logger always returns nil: an error of the `Output` writer is
not reported.

## Backends

No backend records its own operations. `pkg/local` holds an
`auditlog.AuditLogger` for replication and imports `pkg/auditlog` only. The
default, set by `Configure`, is `auditlog.NewNoOpAuditLogger()`; the consumer
injects a real logger with `SetAuditLogger` and reads it with `GetAuditLogger`:

```go
import (
    "github.com/jeremyhahn/go-objstore/pkg/audit"
    "github.com/jeremyhahn/go-objstore/pkg/local"
)

store := local.New().(*local.Local)
store.SetAuditLogger(audit.NewDefaultAuditLogger())
```

A consumer that does not use audit never links `pkg/audit`, and with it gin,
the mongo bson codec or ugorji.

## Servers and replication

The REST, gRPC, QUIC, Unix and MCP servers name the types through `pkg/auditlog`
(`auditlog.AuditLogger`, `auditlog.EventObjectCreated`,
`auditlog.ResultSuccess`, ...) and obtain the implementation and middleware from
`pkg/audit`. `pkg/replication` uses `pkg/auditlog` only: the caller passes the
logger (`ReplicationConfig.AuditLog` on the facade), and nil means the no-op
logger.

## Pinned by a test

`internal/depguard` runs `go list -deps` for every backend package (`local`,
`memory`, `s3`, `gcs`, `azure`, `glacier`, `azurearchive`) and fails if
the graph includes `github.com/gin-gonic/gin`, `go.mongodb.org/mongo-driver`,
`github.com/ugorji/go`, `pkg/audit` or `pkg/server`.
