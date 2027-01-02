# Server Configuration (file, environment, flags)

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-10-09
> Conflicts with this document are defects. Fix them here first.

Every server binary — `objstore-server`, `objstore-grpc-server`,
`objstore-rest-server`, `objstore-quic-server` and `objstore-mcp-server` —
resolves its settings through one configuration layer
(`internal/serverconfig`, built on viper). Every setting, including every
listen host, port, address and socket path, can be set three ways:

| Layer | How | Example (REST bind host) |
|-------|-----|--------------------------|
| Flag | the binary's command-line flag | `objstore-server -rest-host 192.0.2.5` |
| Environment | `OBJSTORE_` + key path, upper case, `.` → `_` | `OBJSTORE_REST_HOST=192.0.2.5` |
| Config file | YAML named by `-config <file>` or `OBJSTORE_CONFIG` | `rest:` / `  host: 192.0.2.5` |

Precedence is **flags > environment > config file > built-in defaults**. A
flag overrides the lower layers only when it is given on the command line, so a
flag's default never masks a value from the environment or the file. `-config`
wins over `OBJSTORE_CONFIG`. The file is optional; when one is named it must
exist, and unknown keys are rejected at startup, as are invalid values
(for example a port outside 0-65535, an address that is not `host:port`, a TLS
certificate without its key or a key without its certificate, a gRPC message
limit outside 1048576-2147483647 bytes, or an MCP mode
other than `stdio`/`http`). A configured TLS key pair that cannot be loaded
stops that transport; it never falls back to plaintext.

`rest.host` may be an IPv6 literal without brackets (`::1`); the listener
address is joined as `[::1]:8080`. Every problem is reported at once.

The built-in defaults of the listen addresses are the transport packages' own
defaults (`restserver.DefaultServerConfig()`, `grpcserver.DefaultServerOptions()`,
`quicserver.DefaultOptions()`, `mcpserver.DefaultServerConfig()`,
`unixserver.DefaultConfig()`), so the value lives in one place.

A commented template of every key and its default ships as
[`configs/objstore-server.yaml.example`](../../configs/objstore-server.yaml.example).
Each binary reads the sections for the transports it serves.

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
| `lifecycle.run` | `OBJSTORE_LIFECYCLE_RUN` | `true` | `-lifecycle-run` | `-lifecycle-run` (all) |
| `lifecycle.manager` | `OBJSTORE_LIFECYCLE_MANAGER` | `persistent` | `-lifecycle-manager` | `-lifecycle-manager` (all) |
| `lifecycle.policy_file` | `OBJSTORE_LIFECYCLE_POLICY_FILE` | `""` (`.lifecycle-policies.json`) | `-lifecycle-policy-file` | `-lifecycle-policy-file` (all) |
| `lifecycle.interval` | `OBJSTORE_LIFECYCLE_INTERVAL` | `1h` | `-lifecycle-interval` | `-lifecycle-interval` (all) |
| `auth.client_ca` | `OBJSTORE_AUTH_CLIENT_CA` | — | — | — |
| `auth.roles` | file only | — | — | — |
| `auth.identities` | file only | — | — | — |
| `replication.allow_client_local_backends` | `OBJSTORE_REPLICATION_ALLOW_CLIENT_LOCAL_BACKENDS` | `false` | `-replication-allow-client-local-backends` | `-replication-allow-client-local-backends` (all) |

`tls_cert` and `tls_key` are set together or not at all, on every listener.
On REST and MCP HTTP they serve TLS; without `auth` the listener asks for no
client certificate.

The `auth` section turns on mutual TLS and role-based access control on every
transport; with `auth` set, every enabled gRPC, REST, QUIC and MCP HTTP
listener needs `tls_cert` and `tls_key`. Without it, each listener logs a
warning that it serves unauthenticated. See
[Server Authentication](auth.md) for the roles, identities and fail-closed
rules.

Rate limiting and audit logging apply to every transport a binary serves,
standalone or combined, with one audit logger per process. Audit records go to
standard output, or to standard error when `mcp.mode` is `stdio`, where standard
output carries the JSON-RPC stream.

The `lifecycle` section applies to every server binary (`objstore-server` and
the `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server` and
`objstore-mcp-server` single-transport servers) with the `local` backend; other
backends ignore it (one info line at startup). With `lifecycle.run: true` the server applies every
lifecycle policy once each `lifecycle.interval`; with `false` it starts no
scheduled pass (`ApplyPolicies` still runs one on request). The `persistent`
manager keeps policies across restarts in a file in `path`; `memory` loses them
on exit. `lifecycle.manager` must be `persistent` or
`memory`, and `lifecycle.interval` a positive duration, also when `run` is
`false`.

`lifecycle.run` is on by default, so the server deletes and archives by itself,
without a request, as soon as a stored rule is due. **No `delete` or `archive`
rule may cover a backup repository.** A rule covers one when its prefix is the
start of the repository's prefix, is empty, or lies inside the repository. Such a
rule removes data that kept snapshots still need, because it knows only the age
of an object. The retention of a repository is the `prune` of the
[backup agent](../backup-agent/README.md) and nothing else. The server does not
check this. The check belongs to the backup agent, which is to refuse to run
beside such a rule (#384). The agent does not have that check yet, so make it
yourself before you start the server on a store with backups:

1. Start the server with the configuration it will run with (the same flags,
   environment and config file) and add `-lifecycle-run=false`. A flag wins over
   the environment and the file, so no scheduled pass runs. Send no apply
   request.
2. List the policies through that server, for example over REST:

   ```bash
   objstore --server http://localhost:8080 policy list
   ```

   Compare the prefix of each rule with the prefix of every repository. Remove a
   rule that covers one through the same server.
3. Only then start the server without `-lifecycle-run=false`.

Make the same comparison before you add a rule. Do not make it with
`objstore policy list` without `--server`: that command opens a store of its own,
`./storage` unless `--backend-path` names another, and reads
`.lifecycle-policies.json` there. The server uses the store in its own `path` and
the policy file below, so the two lists can differ.

The policy file is `.lifecycle-policies.json` in `path`. With
`lifecycle.policy_file` set to another name it is a file below `.tmp-lifecycle`
in `path`: `conf/policies.json` is stored as
`.tmp-lifecycle/conf/policies.json`. Every server reserves both names, whatever
its settings, so no object can have them. The server refuses to start when the
setting has a parent segment (`..`), or is a name the store keeps for something
else: a metadata sidecar, a temporary file, the multipart staging directory or
the replication policy file.

An older release stored a policy file with a custom name directly in `path`. The
server does not read that file, because a client could have written it. It
refuses to start while the file exists there and not below `.tmp-lifecycle`. See
[Move a policy file with a custom name](../lifecycle/README.md#persistent-manager-cli-default).

Several servers, and the CLI, may use one `path` with the `local` backend. Every
process must run a release with both locks, the store lock and the archive lock,
and run as the same user. They must be on one host, or on a file system that
carries `flock` locks between hosts. The lock files are `.tmp-objstore.lock` and
`.tmp-objstore-archive.lock` in `path`; do not remove them while a server runs.
A put or a pass that waits longer than ten seconds for the store lock fails as
unavailable. An archive waits as long for the archive lock. On a platform
without the locks, such as Windows, a pass deletes and archives nothing. See
[Several processes on one directory](../lifecycle/README.md#several-processes-on-one-directory).

A server holds its `local` store while it runs, with a lock on
`.tmp-objstore-hold` in `path`. No setting turns this off. Until the server
stops, `objstore policy add` and `objstore policy remove` without `--server` are
refused on that directory: make the change through a server. Listing the
policies and a manual pass are not refused. A killed server leaves the file
without a lock, and there is nothing to clean. When the server cannot take the
lock, such as on Windows, it logs a warning and starts, and the CLI is not
refused. See
[A server holds its store](../lifecycle/README.md#a-server-holds-its-store).

`archive.allow_client_local_destinations` is off by default: gRPC, REST, QUIC,
MCP and the Unix socket refuse an archive call or lifecycle policy that names a
`local` (filesystem path) destination, because the client would choose a
directory the server's user writes into. Turn it on only where every client is
trusted with the server's filesystem. When it is on, `path` is the only setting
a client may send for a `local` destination; any other is refused as an invalid
argument.

A replication policy's source and destination backend type and settings come
from the client, so a backend whose settings take a filesystem path (`local`)
could read or write any directory the service user can reach. By default the
server refuses such a policy: adding one answers invalid argument (HTTP 400 on
REST and QUIC, `InvalidArgument` on gRPC, a tool error on MCP), and a
replication policy file that already holds one fails to load, with an error
naming the policy ID. Set `replication.allow_client_local_backends: true` only
when every client that may add a policy is trusted with the service user's
filesystem access.

`objstore-server` applies the QUIC body-size, timeout and stream-limit keys too;
they have no flag on that binary but are set through the file or environment.

The server prefix is `OBJSTORE_`. The `objstore` CLI keeps its own
`OBJECTSTORE_*` variables; see [CLI Configuration](cli.md).
