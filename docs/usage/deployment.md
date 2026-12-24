# Deployment

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

How to install and run the server binaries. Every key, flag and environment variable is in [../configuration/servers.md](../configuration/servers.md).

## Binaries

`make build-server` writes `bin/objstore-server`, which serves every transport, and one binary per transport: `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server` and `objstore-mcp-server`.

The binaries take one backend setting, `path`, so they serve the `local` and `memory` backends. To serve `s3`, `gcs` or `azure`, embed a server package in a Go program that builds the backend itself; see [storage-backends.md](storage-backends.md).

Lifecycle and replication policies run only when a client asks (`policy apply`, `replication trigger`); the binaries run neither on a schedule. Call them from a timer.

## Defaults

| Transport | Default |
|---|---|
| gRPC | on, `127.0.0.1:50051` |
| REST | on, `127.0.0.1:8080` |
| QUIC | off, `127.0.0.1:4433`; needs a certificate or `-quic-self-signed` |
| MCP | off, `127.0.0.1:8081` |
| Unix socket | off, `/var/run/objstore.sock` |

The `local` backend has no default path: the server does not start until `path` is set. Without an `auth` section every listener serves unauthenticated, so configure [authentication](../configuration/auth.md) and TLS before binding an address other than loopback.

## systemd

[`packaging/systemd/objstore-server.service`](../../packaging/systemd/objstore-server.service) runs the server as the unprivileged `objstore` user with a read-only file system except its storage root. Its header lists the install commands. The configuration template is [`configs/objstore-server.yaml.example`](../../configs/objstore-server.yaml.example). Keep `path` inside the unit's `ReadWritePaths=`.

## Container

The root `Dockerfile` builds an image with `/app/objstore-server` and `/app/objstore`, run as user ID 1000. `BUILD_BACKENDS` is `all` (default) or `local`.

The default command stores objects in `/tmp/objstore` and serves gRPC, REST, QUIC and MCP on every interface, unauthenticated. To keep the objects, mount a volume writable by user ID 1000 and name its path in the command, with the transports to serve:

```bash
docker run -p 127.0.0.1:8080:8080 -v objstore-data:/data <image> \
  /app/objstore-server -path /data -rest-host 0.0.0.0 -grpc=false
```

## Health and metrics

| Transport | Health | Authorization |
|---|---|---|
| REST, QUIC, MCP over HTTP | `GET /health` | none |
| gRPC | `Health` | see [authentication](../configuration/auth.md) |

REST serves Prometheus metrics at `GET /metrics`; they need authorization unless `rest.metrics_public` is set.
