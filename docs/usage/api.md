# Usage: API

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

The operations an application can perform and their form on each transport. A capability a transport lacks is `MISSING`. REST routes are detailed in [../configuration/rest-server.md](../configuration/rest-server.md); the gRPC contract is `api/proto/objstore.proto`; the embedded Go calls are in [engineering.md](engineering.md).

## Capabilities by transport

| Capability | Embedded Go (`pkg/objstore`) | REST (`/api/v1`) | gRPC (`objstore.v1.ObjectStore`) | QUIC (HTTP/3, root path) | MCP tool | Unix socket method |
|---|---|---|---|---|---|---|
| Put | `Put`, `PutWithContext`, `PutWithMetadata` | `PUT /objects/{key}` | `Put`, `PutStream` (client stream) | `PUT /objects/{key}` | `objstore_put` | `put` |
| Get | `Get`, `GetWithContext` | `GET /objects/{key}` | `Get` (server stream) | `GET /objects/{key}` | `objstore_get` | `get` |
| Delete | `Delete`, `DeleteWithContext` | `DELETE /objects/{key}` | `Delete` | `DELETE /objects/{key}` | `objstore_delete` | `delete` |
| List | `List`, `ListWithContext`, `ListWithOptions` | `GET /objects?prefix=` | `List` | `GET /objects?prefix=` | `objstore_list` | `list` |
| Exists | `Exists` | `HEAD /objects/{key}`, `HEAD /exists/{key}` | `Exists` | `HEAD /objects/{key}`, `HEAD /exists/{key}` | `objstore_exists` | `exists` |
| Get metadata | `GetMetadata` | `GET /metadata/{key}` | `GetMetadata` | `GET /metadata/{key}` | `objstore_get_metadata` | `get_metadata` |
| Update metadata | `UpdateMetadata` | `PUT /metadata/{key}` | `UpdateMetadata` | `PATCH /objects/{key}` | `objstore_update_metadata` | `update_metadata` |
| Health | MISSING | `GET /health` | `Health` | `GET /health` | `objstore_health` | `health` |
| Archive | `Archive` | `POST /archive` | `Archive` | `POST /archive` | `objstore_archive` | `archive` |
| Add lifecycle policy | `AddPolicy` | `POST /policies` | `AddPolicy` | `POST /policies` | `objstore_add_policy` | `add_policy` |
| Remove lifecycle policy | `RemovePolicy` | `DELETE /policies/{id}` | `RemovePolicy` | `DELETE /policies/{id}` | `objstore_remove_policy` | `remove_policy` |
| List lifecycle policies | `GetPolicies` | `GET /policies` | `GetPolicies` | `GET /policies` | `objstore_get_policies` | `get_policies` |
| Apply lifecycle policies | MISSING | `POST /policies/apply` | `ApplyPolicies` | `POST /policies/apply` | `objstore_apply_policies` | `apply_policies` |
| Add replication policy | `EnableReplication` and the replication manager | `POST /replication/policies` | `AddReplicationPolicy` | `POST /replication/policies` | `objstore_add_replication_policy` | `add_replication_policy` |
| Remove replication policy | replication manager | `DELETE /replication/policies/{id}` | `RemoveReplicationPolicy` | `DELETE /replication/policies/{id}` | `objstore_remove_replication_policy` | `remove_replication_policy` |
| List replication policies | replication manager | `GET /replication/policies` | `GetReplicationPolicies` | `GET /replication/policies` | `objstore_list_replication_policies` | `get_replication_policies` |
| Get replication policy | replication manager | `GET /replication/policies/{id}` | `GetReplicationPolicy` | `GET /replication/policies/{id}` | `objstore_get_replication_policy` | `get_replication_policy` |
| Trigger replication | replication manager | `POST /replication/trigger` | `TriggerReplication` | `POST /replication/trigger` | `objstore_trigger_replication` | `trigger_replication` |
| Replication status | replication manager | `GET /replication/status/{id}` | `GetReplicationStatus` | `GET /replication/status/{id}` | `objstore_get_replication_status` | `get_replication_status` |

REST routes in the table are served under `/api/v1` and at the root path; `/health`, `/metrics` and `/swagger/*` exist at the root path only. `GET /metrics` needs authorization unless `rest.metrics_public` is set. The Unix socket also has a `ping` method.

## Request and response differences

The gRPC messages are in `api/proto/objstore.proto`; the REST schemas are served at `/swagger/*`.

| Item | REST | gRPC | QUIC | MCP | Unix socket |
|---|---|---|---|---|---|
| Page size of a list | `limit` (default 100, maximum 1000) | `max_results` | `max` | `max_results` | `max_results` |
| Continue a list | `token` | `continue_from` | `continue` | `continue_from` | `continue_from` |
| Next page in the answer | `next_token`, `truncated` | `next_token`, `truncated` | `next_token`, `truncated` | `next_token`, `truncated` | `next_cursor`, `is_truncated` |
| Custom metadata on put and get | `X-Object-Metadata` header, a JSON object | `Metadata` message | one `X-Meta-<name>` header per key | `metadata` argument | `metadata` parameter |
| Object data | body | bytes | body | base64 string | base64 string |
| Newest backup sets a lifecycle policy keeps | `keep_newest` | `keep_newest` | `keep_newest` | `keep_newest` argument | `keep_newest` parameter |

`keep_newest` is a number of backup sets. It is a whole number from 0 to 2147483647 on every transport, and a listing over JSON leaves it out when it is zero. The rule is in [Keep the newest backup sets](../lifecycle/README.md#keep-the-newest-backup-sets).

QUIC serves the root paths only, without `/api/v1`. Its settings are in [../configuration/quic-server.md](../configuration/quic-server.md).

## Status codes

| Condition | REST, QUIC | gRPC | MCP, Unix socket (JSON-RPC) |
|---|---|---|---|
| Not found | `404` | `NotFound` | `-32004` |
| Already exists | `409` | `AlreadyExists` | `-32005` |
| Invalid argument | `400` | `InvalidArgument` | `-32602` |
| Permission denied | `403` | `PermissionDenied` | `-32001` |
| Unauthenticated | `401` | `Unauthenticated` | `-32002` |
| Rate limit exceeded | `429` | `ResourceExhausted` | `-32029` |
| Unavailable | `503` | `Unavailable` | `-32003` |
| Canceled | `499` | `Canceled` | `-32603` |
| Deadline exceeded | `504` | `DeadlineExceeded` | `-32603` |
| Not implemented by the backend | `501` | `Unimplemented` | `-32006` |
| Precondition failed | `412` | `FailedPrecondition` | `-32007` |
| Any other error | `500` | `Internal` | `-32603` |

Success on REST and QUIC answers `200`, except `201` for an object put, a policy add and a replication policy add, and `204` for an object delete. A REST error body is `{"error", "code", "message"}`.

## Streaming and validation

- A gRPC `Get` streams chunks; metadata arrives in the first message and `is_last` marks the final one.
- A gRPC `PutStream` is the upload counterpart: the first message is a `PutStreamHeader` (key, metadata), every later message a data `chunk`. The server sends its response headers once it accepts the header, stores the object when the client closes the stream, and stores nothing if the stream is cancelled. A missing header or empty key is `InvalidArgument`. Authorization is that of `Put`. Only the unary `Put` is bound by the server's receive limit; the `objstore` CLI and the Go SDK's `PutStream` send chunks of 1 MiB less 1 KiB (so a chunk fits the smallest allowed receive limit), falling back to `Put` against a server without `PutStream`.
- Keys, prefixes and metadata are validated on every transport; a rejected input is a client error, not a backend call.

## Versioning

REST routes are versioned by the `/api/v1` prefix and gRPC by the `objstore.v1` package. The project is pre-1.0; changes are recorded in `CHANGELOG.md`.
