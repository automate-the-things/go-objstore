# Configuration Overview

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

How each go-objstore component takes its settings.

## Feature documents

[Architecture](architecture.md) · [Engineering](engineering.md) · [CLI](cli.md) · [API](api.md) · [User guide](user.md)

## Configuration methods

| Component | Sources, highest precedence first | Reference |
|---|---|---|
| Server binaries (`objstore-server`, `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server`, `objstore-mcp-server`) | flags, `OBJSTORE_*` environment, YAML file named by `-config` or `OBJSTORE_CONFIG`, defaults | [servers.md](servers.md) |
| `objstore` CLI | flags, `OBJECTSTORE_*` environment, `.objstore.yaml`, defaults | [cli.md](cli.md) |
| Embedding applications | Go structs and functional options in `pkg/objstore` and `pkg/server/*` | [api.md](api.md) |

## Server backends

The server binaries pass only `path` to the backend. They serve `local` and `memory`. `-backend s3`, `gcs` and `azure` are accepted, but no setting carries the bucket or account name, so the backend fails to initialize and the server exits. To serve a cloud backend, embed a server package from `pkg/server/*` over a facade configured with that backend ([storage-backends.md](storage-backends.md)).

## Flags common to every server binary

| Flag | Default | Description |
|---|---|---|
| `-backend` | `local` | Storage backend (see above) |
| `-path` | none, required for `local` (`./data` for `objstore-quic-server`) | Storage path |
| `-config` | none | YAML configuration file |
| `-rate-limit` | `false` | Enable rate limiting |
| `-rate-limit-rps` | `100` | Requests per second |
| `-rate-limit-burst` | `200` | Burst size |
| `-rate-limit-per-client` | `false` | Limit each client instead of the whole server |
| `-audit` | `true` | Audit logging |
| `-allow-client-local-archive` | `false` | Let clients name `local` archive destinations |
| `-replication-allow-client-local-backends` | `false` | Let client replication policies name `local` backends |

Flags may be written with one or two dashes.

## Component pages

- [Storage backends](storage-backends.md)
- [Server keys, environment variables and flags](servers.md)
- [Server authentication: mutual TLS and roles](auth.md)
- [gRPC server](grpc-server.md) · [REST server](rest-server.md) · [QUIC server](quic-server.md) · [MCP server](mcp-server.md)
- Unix socket server: `unix.*` keys in [servers.md](servers.md)
- [Encryption](encryption.md)
- [Lifecycle policies](lifecycle.md)

## Credentials

- Credentials are never settings of a backend: a credential key in the settings map is rejected. Go callers pass a `common.Credentials` handle; see [Protected Memory](../architecture/protected-memory.md).
- With no handle, the S3 and GCS backends use the provider's own credential chain.
- Do not commit credentials to a configuration file.

## Validation

A server resolves its configuration once, at startup. An unknown key, a mistyped value, an out-of-range port or message size, a malformed address, or a TLS certificate without its key stops the server with an error that names the setting. Backend settings are checked when the backend initializes.

`configs/objstore-server.yaml.example` is a commented server configuration file.
