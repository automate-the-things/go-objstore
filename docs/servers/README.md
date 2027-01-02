# Servers

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Five servers (gRPC, REST, QUIC, MCP and a Unix socket) give other processes
access to a backend. This page is the reference for their settings.

[User guide](user.md) · [API](api.md) · [Architecture](architecture.md) · [Engineering](engineering.md) · [Mutual TLS and roles](../configuration/auth.md)

## Settings

Every server binary — `objstore-server`, `objstore-grpc-server`,
`objstore-rest-server`, `objstore-quic-server` and `objstore-mcp-server` —
resolves its settings through one configuration layer
(`internal/serverconfig`, built on viper). Every setting can be set in the
config file, all but `auth.roles` and `auth.identities` also in the
environment, and most by a flag; the table under [Keys](#keys) shows which.
The three layers are:

| Layer | How | Example (REST bind host) |
|-------|-----|--------------------------|
| Flag | the binary's command-line flag | `objstore-server -rest-host 192.0.2.5` |
| Environment | `OBJSTORE_` + key path, upper case, `.` → `_` | `OBJSTORE_REST_HOST=192.0.2.5` |
| Config file | YAML named by `-config <file>` or `OBJSTORE_CONFIG` | `rest:` / `  host: 192.0.2.5` |

Precedence is **flags > environment > config file > built-in defaults**. A
flag overrides the lower layers only when it is given on the command line, so a
flag's default never masks a value from the environment or the file. An empty
environment variable counts as not set. `-config`
wins over `OBJSTORE_CONFIG`. The file is optional; when one is named it must
exist, and unknown keys are rejected at startup, as are invalid values
(for example a port outside 0-65535, an address that is not `host:port`, a TLS
certificate without its key or a key without its certificate, a gRPC message
limit outside 1048576-2147483647 bytes, an MCP mode
other than `stdio`/`http`, or the `local` backend without a `path`). A configured TLS key pair that cannot be loaded
stops the server; a transport never falls back to plaintext.

`rest.host` may be an IPv6 literal without brackets (`::1`); the listener
address is joined as `[::1]:8080`. An unreadable file, an unknown key or a value
of the wrong type is reported first; after that, all invalid values are reported
at once.

A binary exits with status 2 when the configuration is invalid and with status 1
when the backend cannot be created. If a gRPC or REST listener, or any listener
of `objstore-server`, cannot start after that (for example because the port is in
use), the server logs the error, stops and exits with status 0;
`objstore-quic-server` and `objstore-mcp-server` exit with status 1. A QUIC
listener that fails after it has started is only logged: the process keeps
running without QUIC. Watch the log, not only the exit status.

The default ports, socket path, timeouts and size limits are the transport
packages' own defaults (`restserver.DefaultServerConfig()`, `grpcserver.DefaultServerOptions()`,
`quicserver.DefaultOptions()`, `mcpserver.DefaultServerConfig()`,
`unixserver.DefaultConfig()`), so each value lives in one place. The binaries
replace a default host that means every interface with loopback.

A commented template of every key and its default ships as
[`configs/objstore-server.yaml.example`](../../configs/objstore-server.yaml.example).
Each binary serves only its own transport, but it checks the whole file. gRPC and
REST are enabled by default, so a single-transport binary with `auth` set also
needs certificates for them unless `grpc.enabled` and `rest.enabled` are `false`.

## Keys

The defaults are safe to start as is: there is no default storage path, so
the `local` backend refuses to start until `path` is set; gRPC, REST and MCP
listen on loopback only; QUIC and MCP are off. To serve other machines, set
the address explicitly (for example `-grpc-addr 0.0.0.0:50051`,
`-rest-host 0.0.0.0`) and enable QUIC or MCP with `-quic=true` or
`-mcp=true`. The single-transport binaries keep their own defaults where the
table notes one.

| Key | Environment | Default | objstore-server flag | Single-transport flag |
|-----|-------------|---------|----------------------|-----------------------|
| `backend` | `OBJSTORE_BACKEND` | `local` | `-backend` | `-backend` |
| `path` | `OBJSTORE_PATH` | none, required for the `local` backend (`./data` for objstore-quic-server) | `-path` | `-path` |
| `grpc.enabled` | `OBJSTORE_GRPC_ENABLED` | `true` | `-grpc` | — |
| `grpc.addr` | `OBJSTORE_GRPC_ADDR` | `127.0.0.1:50051` | `-grpc-addr` | `-addr` (grpc) |
| `grpc.tls_cert` | `OBJSTORE_GRPC_TLS_CERT` | — | `-grpc-tls-cert` | `-tls-cert` (grpc) |
| `grpc.tls_key` | `OBJSTORE_GRPC_TLS_KEY` | — | `-grpc-tls-key` | `-tls-key` (grpc) |
| `grpc.max_recv_msg_size` | `OBJSTORE_GRPC_MAX_RECV_MSG_SIZE` | `33554432` | `-grpc-max-recv-msg-size` | `-max-recv-msg-size` (grpc) |
| `grpc.max_send_msg_size` | `OBJSTORE_GRPC_MAX_SEND_MSG_SIZE` | `10485760` | `-grpc-max-send-msg-size` | `-max-send-msg-size` (grpc) |
| `rest.enabled` | `OBJSTORE_REST_ENABLED` | `true` | `-rest` | — |
| `rest.host` | `OBJSTORE_REST_HOST` | `127.0.0.1` (`localhost` for objstore-rest-server) | `-rest-host` | `-host` (rest) |
| `rest.port` | `OBJSTORE_REST_PORT` | `8080` | `-rest-port` | `-port` (rest) |
| `rest.metrics_public` | `OBJSTORE_REST_METRICS_PUBLIC` | `false` | `-metrics-public` | `-metrics-public` (rest) |
| `rest.tls_cert` | `OBJSTORE_REST_TLS_CERT` | — | — | — |
| `rest.tls_key` | `OBJSTORE_REST_TLS_KEY` | — | — | — |
| `quic.enabled` | `OBJSTORE_QUIC_ENABLED` | `false` | `-quic` | — |
| `quic.addr` | `OBJSTORE_QUIC_ADDR` | `127.0.0.1:4433` | `-quic-addr` | `-addr` (quic) |
| `quic.tls_cert` | `OBJSTORE_QUIC_TLS_CERT` | — | `-quic-tls-cert` | `-tlscert` (quic) |
| `quic.tls_key` | `OBJSTORE_QUIC_TLS_KEY` | — | `-quic-tls-key` | `-tlskey` (quic) |
| `quic.self_signed` | `OBJSTORE_QUIC_SELF_SIGNED` | `false` | `-quic-self-signed` | `-selfsigned` (quic) |
| `quic.max_body_size` | `OBJSTORE_QUIC_MAX_BODY_SIZE` | `104857600` | — | `-maxbodysize` (quic) |
| `quic.read_timeout` | `OBJSTORE_QUIC_READ_TIMEOUT` | `30s` | — | `-readtimeout` (quic) |
| `quic.write_timeout` | `OBJSTORE_QUIC_WRITE_TIMEOUT` | `30s` | — | `-writetimeout` (quic) |
| `quic.idle_timeout` | `OBJSTORE_QUIC_IDLE_TIMEOUT` | `60s` | — | `-idletimeout` (quic) |
| `quic.max_streams` | `OBJSTORE_QUIC_MAX_STREAMS` | `100` | — | `-maxstreams` (quic) |
| `mcp.enabled` | `OBJSTORE_MCP_ENABLED` | `false` | `-mcp` | — |
| `mcp.mode` | `OBJSTORE_MCP_MODE` | `http` | `-mcp-mode` | `-mode` (mcp) |
| `mcp.addr` | `OBJSTORE_MCP_ADDR` | `127.0.0.1:8081` | `-mcp-addr` | `-addr` (mcp) |
| `mcp.tls_cert` | `OBJSTORE_MCP_TLS_CERT` | — | — | — |
| `mcp.tls_key` | `OBJSTORE_MCP_TLS_KEY` | — | — | — |
| `unix.enabled` | `OBJSTORE_UNIX_ENABLED` | `false` | `-unix` | — |
| `unix.socket` | `OBJSTORE_UNIX_SOCKET` | `/var/run/objstore.sock` | `-unix-socket` | — |
| `rate_limit.enabled` | `OBJSTORE_RATE_LIMIT_ENABLED` | `false` | `-rate-limit` | `-rate-limit` (all) |
| `rate_limit.rps` | `OBJSTORE_RATE_LIMIT_RPS` | `100` | `-rate-limit-rps` | `-rate-limit-rps` (all) |
| `rate_limit.burst` | `OBJSTORE_RATE_LIMIT_BURST` | `200` | `-rate-limit-burst` | `-rate-limit-burst` (all) |
| `rate_limit.per_client` | `OBJSTORE_RATE_LIMIT_PER_CLIENT` | `false` | `-rate-limit-per-client` | `-rate-limit-per-client` (all) |
| `audit.enabled` | `OBJSTORE_AUDIT_ENABLED` | `true` | `-audit` | `-audit` (all) |
| `archive.allow_client_local_destinations` | `OBJSTORE_ARCHIVE_ALLOW_CLIENT_LOCAL_DESTINATIONS` | `false` | `-allow-client-local-archive` | `-allow-client-local-archive` (all) |
| `auth.client_ca` | `OBJSTORE_AUTH_CLIENT_CA` | — | — | — |
| `auth.roles` | file only | — | — | — |
| `auth.identities` | file only | — | — | — |
| `replication.allow_client_local_backends` | `OBJSTORE_REPLICATION_ALLOW_CLIENT_LOCAL_BACKENDS` | `false` | `-replication-allow-client-local-backends` | `-replication-allow-client-local-backends` (all) |

`tls_cert` and `tls_key` are set together or not at all, on every listener.
On REST and MCP HTTP they serve TLS; without `auth` the listener asks for no
client certificate.

The `auth` section turns on mutual TLS and role-based access control on every
transport; with `auth` set, every enabled gRPC, REST, QUIC and MCP HTTP
listener needs `tls_cert` and `tls_key`. The standalone QUIC and MCP binaries
check this only when `quic.enabled` or `mcp.enabled` is `true`, so set it. Without `auth`, each listener logs a
warning that it serves unauthenticated. See
[Server Authentication](../configuration/auth.md) for the roles, identities and fail-closed
rules.

Rate limiting and audit logging apply to every transport a binary serves,
standalone or combined, with one audit logger per process. With
`rate_limit.per_client` every client address has its own limit on gRPC, REST and
QUIC; on the Unix socket the client is the peer's user. `rate_limit.rps` and `rate_limit.burst`
are not checked at startup: a `burst` of 0 refuses every request. Audit records go to
standard output, or to standard error when `mcp.mode` is `stdio`, where standard
output carries the JSON-RPC stream.

`archive.allow_client_local_destinations` is off by default: every transport
refuses an archive call, and gRPC, REST, QUIC and MCP a lifecycle policy, with a
`local` (filesystem path) destination, because the client would choose a
directory the server's user writes into. Turn it on only where every client is
trusted with the server's filesystem. A lifecycle policy added over the Unix
socket has no destination at all: the server ignores the destination fields.

A replication policy's source and destination backend type and settings come
from the client, so a backend whose settings take a filesystem path (`local`)
could read or write any directory the service user can reach. By default the
server refuses such a policy: adding one answers invalid argument (HTTP 400 on
REST and QUIC, `InvalidArgument` on gRPC, a tool error on MCP), and a
replication policy file that already holds one fails to load, with an error
naming the policy ID. Set `replication.allow_client_local_backends: true` only
when every client that may add a policy is trusted with the service user's
filesystem access. The policy file is stored under `path`: without a `path`, which
only a backend other than `local` allows, the server runs without replication.

`objstore-server` applies the QUIC body-size, timeout and stream-limit keys too;
they have no flag on that binary but are set through the file or environment. A
QUIC body size or timeout of 0 or less means the default. `quic.max_streams` sets
the bidirectional and the unidirectional limit; 0 means 100, and a negative value
allows no streams at all.

The server prefix is `OBJSTORE_`. The `objstore` CLI keeps its own
`OBJECTSTORE_*` variables; see [the CLI page](../cli/cli.md#configuration-file).

Flags may be written with one or two dashes.

## Limits

These limits have no setting unless the table names one.

| Transport | Largest upload | Time limit |
|-----------|----------------|------------|
| gRPC | `Put`: `grpc.max_recv_msg_size`; with `PutStream` that is the limit of one chunk. Neither works on [`s3`](#uploads-to-s3) | - |
| REST | request body 100 MiB, then `413`; without `Content-Length` a longer body is refused with `500`, or `400` as a multipart form | 60 s to read a request, 60 s to write the answer |
| QUIC | `quic.max_body_size`, then `413` | `quic.write_timeout` for a put, a delete, a policy apply or a replication trigger, `quic.read_timeout` for a get or a list; an archive and `HEAD /exists/{key}` have no limit |
| MCP HTTP | request body 100 MiB | 60 s to read a request, 60 s to write the answer |
| Unix socket | request line 10 MiB, base64 data included; a longer line closes the connection | 30 s to receive a request line; an idle connection is closed after 30 s |

An object that takes longer than the time limit to transfer is cut off. Over QUIC
the backend applies the limit, and the `local` backend does not stop a transfer
that has started. A QUIC policy apply that reaches the limit skips the remaining objects and
still answers `200`. Use gRPC
`PutStream` and `Get` for large objects or slow links. Over QUIC, always send
`Content-Length`: a longer body without it is stored cut off at the limit, and
the answer is still `201`.

### Uploads to `s3`

An application that embeds a server package can serve the `s3` backend. That
backend can store only from a reader that can seek, and most uploads reach it as
a stream that cannot. Amazon S3 then refuses an object that is not empty,
whatever its size:

| Upload | On `s3` |
|---|---|
| gRPC `Put` and `PutStream` | fails |
| REST `PUT` with the raw body | fails |
| QUIC `PUT` | fails |
| REST `PUT` as `multipart/form-data` | works |
| MCP and Unix socket | works |

For an object that is too large for these, use the Go library with a reader that
can seek, such as an `*os.File`.

## Transports

`objstore-server` serves every transport; each other binary serves one. Which
backends a server can use is in
[Configuration](../configuration/README.md#server-backends).

### gRPC

```bash
objstore-grpc-server -addr 0.0.0.0:50051 -path /var/lib/objstore \
  -tls-cert /etc/objstore/tls/server.crt -tls-key /etc/objstore/tls/server.key
```

- Without a certificate and key the server listens in plaintext.
- The receive limit bounds each message: a whole unary `Put`, or one chunk of a `PutStream`. gRPC sets no limit on the size of a whole `PutStream`, but the backend can: on `s3` both calls fail ([Uploads to `s3`](#uploads-to-s3)). `Get` streams 64 KiB chunks.
- The standard health service (`grpc.health.v1.Health`) is always registered and reports `SERVING` for the server and for `objstore.ObjectStore`. Server reflection is off in the binaries.

  ```bash
  grpc_health_probe -addr=localhost:50051
  ```

### REST

```bash
objstore-rest-server -host 0.0.0.0 -port 8080 -path /var/lib/objstore
```

TLS has no flag: set `rest.tls_cert` and `rest.tls_key` in the file or environment. The fixed limits and headers are in [Engineering](engineering.md#rest).

### QUIC

```bash
objstore-quic-server -addr 0.0.0.0:4433 -path /var/lib/objstore \
  -tlscert /etc/objstore/tls/server.crt -tlskey /etc/objstore/tls/server.key
```

QUIC listens on UDP and requires TLS 1.3. With neither a key pair nor the self-signed option, `objstore-quic-server` exits, and `objstore-server` logs a warning and runs without QUIC. The self-signed certificate is generated in memory, for testing only; without `auth` it is used even when a key pair is set.

### MCP

```bash
objstore-mcp-server -path /var/lib/objstore              # HTTP on 127.0.0.1:8081
objstore-mcp-server -mode stdio -path /var/lib/objstore  # for a client that spawns the server
```

TLS has no flag: set `mcp.tls_cert` and `mcp.tls_key` in the file or environment. The address applies to `http` mode only.
