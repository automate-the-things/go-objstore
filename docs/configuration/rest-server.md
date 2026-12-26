# REST API Server Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Two binaries serve REST: `objstore-rest-server`, and `objstore-server`, which also serves gRPC, QUIC, MCP and the Unix socket. Keys and environment variables behind the flags: [servers.md](servers.md). Flags every server shares, and which backends a server can use: [README.md](README.md).

## Flags

| `objstore-rest-server` | `objstore-server` | Default | Description |
|---|---|---|---|
| (always on) | `-rest` | `true` | Enable the REST server |
| `-host` | `-rest-host` | `localhost` / `127.0.0.1` | Interface to bind; `0.0.0.0` serves other machines |
| `-port` | `-rest-port` | `8080` | Port |
| `-metrics-public` | `-metrics-public` | `false` | Serve `/metrics` without authorization |

```bash
objstore-rest-server -host 0.0.0.0 -port 8080 -path /var/lib/objstore
```

TLS has no flag: set `rest.tls_cert` and `rest.tls_key` in the file or environment. Mutual TLS and roles are configured with the `auth.*` keys: [auth.md](auth.md).

## Server defaults

| Setting | Value |
|---|---|
| Read, write, idle timeout | 60s, 60s, 120s |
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
    CertFile: "/etc/objstore/tls/server.crt",
    KeyFile:  "/etc/objstore/tls/server.key",
}
config.Authenticator = authenticator // adapters.Authenticator
config.Authorizer = authorizer       // adapters.Authorizer

server, err := restserver.NewServer(nil, config)
```

The handlers serve the initialized `pkg/objstore` facade, so the storage argument may be `nil`.

## Routes

Object, archive, policy and replication routes are served under `/api/v1` and at the root path.

| Method and path | Operation |
|---|---|
| `GET /api/v1/objects` | List objects |
| `PUT`, `GET`, `HEAD /api/v1/objects/{key}` | Store, read, check an object |
| `DELETE /api/v1/objects/{key}` | Delete an object (`204 No Content`) |
| `HEAD /api/v1/exists/{key}` | Check existence |
| `GET`, `PUT /api/v1/metadata/{key}` | Read, replace metadata |
| `POST /api/v1/archive` | Copy an object to an archive destination |
| `GET`, `POST /api/v1/policies` | List, add lifecycle policies |
| `DELETE /api/v1/policies/{id}` | Remove a lifecycle policy |
| `POST /api/v1/policies/apply` | Apply lifecycle policies |
| `GET`, `POST /api/v1/replication/policies` | List, add replication policies |
| `GET`, `DELETE /api/v1/replication/policies/{id}` | Read, remove a replication policy |
| `POST /api/v1/replication/trigger` | Run a sync; `policy_id` selects one policy |
| `GET /api/v1/replication/status/{id}` | Replication status |
| `GET /health` | Health check, no authentication |
| `GET /metrics` | Prometheus metrics; authorized unless `-metrics-public` |
| `GET /swagger/*` | Swagger UI |

List query parameters: `prefix`, `delimiter`, `limit` (or `max_results`) and `token`, the continuation token of the previous page. `GET /api/v1/policies` takes `prefix`.

The schema is [api/openapi/objstore.yaml](../../api/openapi/objstore.yaml).
