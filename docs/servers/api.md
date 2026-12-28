# Servers: API

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

The operations an application can perform and their form on each transport. A capability a transport lacks is `MISSING`. The REST schema is [objstore.yaml](../../api/openapi/objstore.yaml); the gRPC contract is [objstore.proto](../../api/proto/objstore.proto); the embedded Go calls are in [Facade: Engineering](../facade/engineering.md).

`POST /replication/policies` over REST requires these fields (schema `ReplicationPolicyRequest`). A request without one of them answers `400`:

| Field | Value |
|---|---|
| `id` | Policy ID, not empty |
| `source_backend` | Backend type of the source, not empty; there is no default |
| `destination_backend` | Backend type of the destination, not empty |
| `check_interval_seconds` | Whole number of seconds from 1 through 9223372036. The client must check the upper bound: the server refuses only zero and negative values, and stores a larger value as a different interval, which can be negative |

Send `enabled` as `true` for an active policy: without the field the policy is stored disabled.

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

REST routes in the table are served under `/api/v1` and at the root path; `/health`, `/metrics` and `/swagger/*` exist at the root path only. `rest.metrics_public` controls only whether `/metrics` skips the configured authentication and authorization. With `false`, the default, the route passes through them, but without an [`auth` section](../configuration/auth.md) they allow every request, so anyone who can reach the listener can read the metrics. The Unix socket also has a `ping` method.

## Request and response differences

`/swagger/*` on REST serves only the files of the Swagger UI. The server has no API document for it, so the page shows no operations. The REST schema is the file [objstore.yaml](../../api/openapi/objstore.yaml) in the repository; no server serves it.

| Item | REST | gRPC | QUIC | MCP | Unix socket |
|---|---|---|---|---|---|
| Page size of a list | `limit` (default 100, maximum 1000) | `max_results` (default 1000) | `max` (default 1000) | `max_results` (default 1000) | `max_results` (default 1000) |
| Continue a list | `token` | `continue_from` | `continue` | `continue_from` | `continue_from` |
| Next page in the answer | `next_token`, `truncated` | `next_token`, `truncated` | `next_token`, `truncated` | `next_token`, `truncated` | `next_cursor`, `is_truncated` |
| Directories, when the list has a `delimiter` | `common_prefixes` | `common_prefixes` | `prefixes` | MISSING; there is no `delimiter` | MISSING |
| Custom metadata on put and get | `X-Object-Metadata` header, a JSON object | `Metadata` message | one `X-Meta-<name>` header per key | `metadata.custom` argument on put; `objstore_get` does not return it, `objstore_get_metadata` does | `metadata.custom` parameter on put, `metadata.custom` field in the answer |
| Object data | body | bytes | body | base64 string | base64 string |

QUIC serves the root paths only, without `/api/v1`. Its settings are in [README.md](README.md#quic). A metadata name put over QUIC is stored in canonical header case: `X-Meta-author` is stored as `Author`.

REST `PUT /objects/{key}` takes the object as the raw body, with its `Content-Type`, `Content-Encoding` and `X-Object-Metadata` headers, or as `multipart/form-data` with the data in the field `file` and optional JSON in the field `metadata`.

REST `GET /objects` also takes `prefix`, `delimiter` and `max_results`, a second name for `limit`. A `limit` that is negative or not a number answers `400`; one above 1000 counts as 1000. Over QUIC a `max` that is not a number is ignored. MCP lists return keys only, without size or time. `add_policy` over the Unix socket ignores the archive destination. `GET /policies` takes `prefix` on REST and QUIC and returns the policies whose own prefix is exactly that value. Applying lifecycle policies looks only at the first 1000 objects of the backend on every transport, and skips an object that it cannot delete or archive without an error in the answer. `POST /replication/trigger` runs the policy that `policy_id` selects, or every enabled policy without one. Over REST a `policy_id` in the JSON body goes before the one in the query; a body that cannot be decoded is not reported ([Replication](../replication/README.md#rest)).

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

Success on REST and QUIC answers `200`, except `201` for an object put, a policy add and a replication policy add, and `204` for an object delete. A REST error body is `{"error", "code", "message"}`; the answer to a request over the rate limit has no `code`.

- REST `GET /objects/{key}` answers `404` for every failure to look up or open the object, also when the backend is unavailable. `GET /metadata/{key}` answers with the code in the table.
- A read error after a REST or QUIC download has started cannot change the status: the answer is `200` and the body ends early. If the objects are not encrypted by the application that embeds the server, compare the number of bytes received, before any `Content-Encoding` is decoded, with the `Content-Length` header, and discard the object when they differ. Many HTTP clients report this difference as an error. Without a `Content-Length` header, compare with the `size` that `GET /metadata/{key}` returns.
- That comparison does not work when the application [encrypts the objects](../encryption/architecture.md#layers), at rest on `local` or with the encrypting wrapper. `Content-Length` and `size` are then the size of the ciphertext, and the body is the plaintext. With a ciphertext longer than the plaintext, a complete download over REST or QUIC looks cut off, and an HTTP client can report an error for it. Neither transport tells such a download from one that a read error cut off. Use a gRPC `Get` for these objects: only a complete download ends with a message that has `is_last` set, and a read error ends the call with an error status.
- REST and QUIC answer `413` to an upload over the [body limit](README.md#limits) only when the request has a `Content-Length` over the limit. A longer REST upload without `Content-Length` answers `500`, or `400` as `multipart/form-data`. After a `500` the `gcs` backend has still stored the data up to the limit, and this cut-off object replaces an existing one with the same key; the other backends store nothing. A longer QUIC upload without `Content-Length` is stored cut off at `quic.max_body_size`, and the answer is still `201`. Always send `Content-Length` over REST and QUIC, so that the server refuses the upload before it stores any data.
- REST answers `429` with the headers `Retry-After`, `X-RateLimit-Limit` and `X-RateLimit-Burst`.
- REST answers `403` to a path or method it does not serve, also without `auth`. QUIC answers `404` or `405`.
- An MCP tool call with a missing or wrong argument, or an unknown tool name, answers `-32603`, not `-32602`. An invalid key or metadata answers `-32602`.
- MCP over HTTP refuses a request before JSON-RPC with a plain HTTP status: `401` unauthenticated, `403` permission denied, `429` rate limit exceeded (or `-32029`), `405` for a method other than `POST`. Every JSON-RPC error comes with HTTP `200`. A body over the limit is a JSON-RPC parse error, not `413`.
- The Unix socket answers `-32001` to a caller that it cannot authenticate, not `-32002`.
- gRPC `Archive` and `AddPolicy` answer `InvalidArgument` when the server cannot open the archive destination, whatever the cause; REST and QUIC answer `400`. A gRPC `Get` that passes its deadline between two chunks can answer `Canceled`. A `Put` over the receive limit answers `ResourceExhausted`.

## Streaming and validation

- A gRPC `Get` streams chunks; metadata arrives in the first message and `is_last` marks the final one.
- A gRPC `PutStream` is the upload counterpart: the first message is a `PutStreamHeader` (key, metadata), every later message a data `chunk`. The server sends its response headers once it accepts the header, stores the object when the client closes the stream, and stores nothing if the stream is cancelled. A missing header or empty key is `InvalidArgument`. Authorization is that of `Put`. The server's receive limit holds for each message: the whole object in a unary `Put`, one chunk in a `PutStream`. An object sent with `PutStream` may be larger than the limit. On the `s3` backend both calls fail ([Uploads to `s3`](README.md#uploads-to-s3)). The `objstore` CLI and the Go SDK's `PutStream` send chunks of 1 MiB less 1 KiB (so a chunk fits the smallest allowed receive limit), falling back to `Put` against a server without `PutStream`.
- Keys, prefixes and metadata are validated on every transport; a rejected input is a client error, not a backend call. QUIC cleans the key in `/objects/{key}` and `/metadata/{key}` before it validates it: `a/../b` becomes `b`, and `a/./b`, `a//b` and `a/b/` become `a/b`. It authorizes and uses the cleaned key and does not report the change, so a put, get or delete of `a/../b` acts on `b`. A key that is `..`, or still starts with `../` or `/`, after that is refused with `400`. A client that wants such keys refused must check them before it sends the request.

## MCP

- **stdio**: JSON-RPC 2.0 over standard input and output. Each message has a `Content-Length` header before the JSON, not one JSON message per line, so a client that expects line-delimited messages cannot connect. Logs and audit records go to standard error.
- **http**: JSON-RPC 2.0 over HTTP `POST`, request body at most 100 MiB. `GET /health` returns `OK` without authentication.

Methods: `initialize`, `ping`, `tools/list`, `tools/call`, `resources/list`, `resources/read`.

Object data is base64-encoded in both directions. `objstore_put` rejects data that is not base64.

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "tools/call",
  "params": {
    "name": "objstore_get",
    "arguments": { "key": "path/to/object" }
  }
}
```

The result is one `text` content item that holds a JSON document:

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "result": {
    "content": [
      { "type": "text", "text": "{\"key\":\"path/to/object\",\"data\":\"aGVsbG8=\"}" }
    ]
  }
}
```

## Versioning

REST routes are versioned by the `/api/v1` prefix and gRPC by the `objstore.v1` package. The project is pre-1.0, so routes, server keys and flags may change between releases; changes are recorded in `CHANGELOG.md`.
