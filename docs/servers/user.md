# Servers: User Guide

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

How to install, configure and run the server binaries. Every key, flag and environment variable is in [README.md](README.md).

## Binaries

`make build-server` writes `bin/objstore-server`, which serves every transport, and one binary per transport: `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server` and `objstore-mcp-server`.

The binaries take one backend setting, `path`, so they serve the `local` and `memory` backends. To serve `s3`, `gcs` or `azure`, embed a server package in a Go program that builds the backend itself; see [Storage backends](../backends/user.md).

Lifecycle and replication policies run only when a client asks (`policy apply`, `replication trigger`); the binaries run neither on a schedule. Call them from a timer.

One `policy apply` request to a server looks only at the first 1000 objects of the backend. Objects after those are reached only when enough earlier ones have been removed. An object that cannot be deleted or archived is skipped, and the answer still reports success; compare its count of processed objects with what you expect.

## First run

```bash
make build-server
bin/objstore-server -path /var/lib/objstore
```

The user that runs the server needs write access to that directory. This serves gRPC on `127.0.0.1:50051` and REST on `127.0.0.1:8080`, without authentication.

## Defaults

| Transport | Default |
|---|---|
| gRPC | on, `127.0.0.1:50051` |
| REST | on, `127.0.0.1:8080` |
| QUIC | off, `127.0.0.1:4433`; needs a certificate or `-quic-self-signed` |
| MCP | off, `127.0.0.1:8081` |
| Unix socket | off, `/var/run/objstore.sock` |

The `local` backend has no default path: the server does not start until `path` is set. Without an `auth` section every listener serves unauthenticated, so configure [authentication](../configuration/auth.md) and TLS before binding an address other than loopback.

## Common tasks

**Change a setting.** Pick any one layer. Flag beats environment beats file beats default.

```bash
objstore-server -path /var/lib/objstore -rest-host 192.0.2.10
OBJSTORE_REST_HOST=192.0.2.10 objstore-server -path /var/lib/objstore
```

**Use a config file.** Copy `configs/objstore-server.yaml.example`, edit it, and name it:

```bash
objstore-server -config /etc/objstore/objstore.yaml
# or: OBJSTORE_CONFIG=/etc/objstore/objstore.yaml objstore-server
```

**Turn a transport off or on.** `-grpc`, `-rest`, `-quic`, `-mcp`, `-unix` (gRPC and REST are on by default; QUIC, MCP and the Unix socket are off). A boolean flag takes its value after `=`: `-grpc=false`.

**Add TLS.** Set the transport's certificate and key together (`-grpc-tls-cert` and `-grpc-tls-key`, and `-quic-tls-cert` and `-quic-tls-key`). REST and MCP have no flag: set `rest.tls_cert` and `rest.tls_key`, or `mcp.tls_cert` and `mcp.tls_key`, in the file or environment. For QUIC testing only, `-quic-self-signed`.

**Keep secrets out of files.** Supply credentials through environment variables or the cloud provider's credential chain, not flags or committed files.

## systemd

[`packaging/systemd/objstore-server.service`](../../packaging/systemd/objstore-server.service) runs the server as the unprivileged `objstore` user with a read-only file system except its storage root, `/run/objstore` and a private `/tmp`. Its header lists the install commands. The configuration template is [`configs/objstore-server.yaml.example`](../../configs/objstore-server.yaml.example). Keep `path` inside the unit's `ReadWritePaths=`. The unit sets `OBJSTORE_UNIX_SOCKET`, which overrides `unix.socket` in the file.

The unit restarts the server only after a failure: a non-zero exit status or a kill, for example when memory runs out. When a listener cannot start, for example because its port is in use, the server logs the error and exits with status 0, so systemd does not restart it. Check the log and start the unit again.

## Container

The root `Dockerfile` builds an image with `/app/objstore-server` and `/app/objstore`, run as user ID 1000. `BUILD_BACKENDS` is `all` (default) or `local`.

The default command stores objects in `/tmp/objstore` and serves gRPC, REST and MCP on every interface, unauthenticated. It also turns QUIC on but gives no certificate, so the server logs a warning and runs without QUIC. To keep the objects, mount a volume writable by user ID 1000 and name its path in the command, with the transports to serve. A new named volume belongs to root, so change its owner once:

```bash
docker run --rm --user 0 -v objstore-data:/data <image> chown 1000:1000 /data
docker run -p 127.0.0.1:8080:8080 -v objstore-data:/data <image> \
  /app/objstore-server -path /data -rest-host 0.0.0.0 -grpc=false
```

## Health and metrics

| Transport | Health | Authorization |
|---|---|---|
| REST, QUIC, MCP over HTTP | `GET /health` | none |
| gRPC | `Health` | see [authentication](../configuration/auth.md) |

REST serves Prometheus metrics at `GET /metrics`. `rest.metrics_public` controls only whether `/metrics` skips the configured authentication and authorization. With `false`, the default, the route passes through them, but without an [`auth` section](../configuration/auth.md) they allow every request, so anyone who can reach the listener can read the metrics. To protect them, configure authentication and authorization and leave `rest.metrics_public` at `false`.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| Server exits at startup naming a key | Unknown or mistyped key in the file, or a value out of range. Fix the named key. |
| Server exits naming a missing file | `-config` or `OBJSTORE_CONFIG` names a file that does not exist. |
| Server stops with TLS set | The certificate and key must both be given and loadable. There is no plaintext fallback. |
| Server stops with status 0 and `Server error` in the log | A listener could not start or failed, often because the address is in use. Free the address or change it. |
| REST answers `413` | The request body is over 100 MiB. Without `Content-Length` the answer is `500` or `400`. See [Limits](README.md#limits). |
| A long transfer is cut off | It took longer than the transport's time limit. See [Limits](README.md#limits). |
| A flag seems ignored | A flag overrides lower layers only when passed on the command line. Check the flag name against `-h`. |
| Server exits with a missing bucket or account name | The server binaries cannot configure a cloud backend. Embed the server package instead. |
