# MCP Server Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Two binaries serve the Model Context Protocol: `objstore-mcp-server`, and `objstore-server`, which also serves gRPC, REST, QUIC and the Unix socket. Keys and environment variables behind the flags: [servers.md](servers.md). Flags every server shares, and which backends a server can use: [README.md](README.md).

## Flags

| `objstore-mcp-server` | `objstore-server` | Default | Description |
|---|---|---|---|
| (always on) | `-mcp` | `false` | Enable the MCP server |
| `-mode` | `-mcp-mode` | `http` | `stdio` or `http` |
| `-addr` | `-mcp-addr` | `127.0.0.1:8081` | Listen address in `http` mode |

```bash
objstore-mcp-server -path /var/lib/objstore              # HTTP on 127.0.0.1:8081
objstore-mcp-server -mode stdio -path /var/lib/objstore  # for a client that spawns the server
```

TLS has no flag: set `mcp.tls_cert` and `mcp.tls_key` in the file or environment. Mutual TLS and roles are configured with the `auth.*` keys: [auth.md](auth.md).

## Transports

- **stdio**: JSON-RPC 2.0 over standard input and output. Logs and audit records go to standard error.
- **http**: JSON-RPC 2.0 over HTTP `POST`, request body at most 100 MB. `GET /health` returns `OK` without authentication.

Methods: `initialize`, `ping`, `tools/list`, `tools/call`, `resources/list`, `resources/read`.

## Tools

| Group | Tools |
|---|---|
| Objects | `objstore_put`, `objstore_get`, `objstore_delete`, `objstore_list`, `objstore_exists` |
| Metadata | `objstore_get_metadata`, `objstore_update_metadata` |
| Service | `objstore_health`, `objstore_archive` |
| Lifecycle | `objstore_add_policy`, `objstore_remove_policy`, `objstore_get_policies`, `objstore_apply_policies` |
| Replication | `objstore_add_replication_policy`, `objstore_remove_replication_policy`, `objstore_list_replication_policies`, `objstore_get_replication_policy`, `objstore_trigger_replication`, `objstore_get_replication_status` |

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

## Embedding

`mcpserver.ServerConfig` (`pkg/server/mcp`) adds what the binaries do not expose:

| Field | Purpose |
|---|---|
| `Authenticator`, `Authorizer` | Custom adapters, enforced in HTTP mode |
| `EnforceStdioAuthz` | Enforce the authorizer in stdio mode too |
| `MaxBodySize` | HTTP request body limit |
| `ResourcePrefix` | Prefix of the listed resources |
| `Backend` | Facade backend to serve; empty is the default backend |
