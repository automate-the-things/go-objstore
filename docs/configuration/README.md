# Configuration Overview

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

How each go-objstore component takes its settings.

## Configuration methods

| Component | Sources, highest precedence first | Reference |
|---|---|---|
| Server binaries (`objstore-server`, `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server`, `objstore-mcp-server`) | flags, `OBJSTORE_*` environment, YAML file named by `-config` or `OBJSTORE_CONFIG`, defaults | [Servers](../servers/README.md) |
| `objstore` CLI | flags, `OBJECTSTORE_*` environment, `.objstore.yaml` in the home or the current directory (or the file named by `--config`), defaults | [CLI](../cli/cli.md#configuration-file) |
| Embedding applications | Go structs and functional options in `pkg/objstore` and `pkg/server/*` | [Facade](../facade/engineering.md#initialize), [Servers](../servers/engineering.md#embedding) |

## Server backends

The server binaries pass only `path` to the backend. They serve `local` and `memory`. `-backend s3`, `gcs` and `azure` are accepted, but no setting carries the bucket or account name, so the backend fails to initialize and the server exits. To serve a cloud backend, embed a server package from `pkg/server/*` over a facade configured with that backend ([Storage backends](../backends/user.md#create-a-backend)).

## Settings pages

- [Storage backends](../backends/user.md#settings)
- [Server keys, environment variables and flags](../servers/README.md#keys), and notes for [gRPC](../servers/README.md#grpc), [REST](../servers/README.md#rest), [QUIC](../servers/README.md#quic) and [MCP](../servers/README.md#mcp)
- [Server authentication: mutual TLS and roles](auth.md)
- [CLI](../cli/cli.md#configuration-file)
- [Encryption](../encryption/engineering.md)
- [Lifecycle policies](../lifecycle/user.md)
- [Replication](../replication/README.md)
- [Backup agent](../backup-agent/README.md#configuration-file)

Lifecycle and replication policies are runtime data, not startup configuration. They are managed through each transport's [API](../servers/api.md).

## Credentials

- Credentials are never settings of a backend: a credential key in the settings map is rejected. Go callers pass a `common.Credentials` handle; see [Protected Memory](../protected-memory/architecture.md).
- `gcs` authenticates with the provider's own credential chain. `s3` does so when no handle is given.
- Do not commit credentials to a configuration file.

## Validation

A server resolves its configuration once, at startup. An unknown key, a mistyped value, an out-of-range port or message size, a malformed address, or a TLS certificate without its key stops the server with an error that names the setting and exit status 2. The `auth` section has [more startup checks](auth.md#fail-closed-rules). Backend settings are checked when the backend initializes.

`configs/objstore-server.yaml.example` is a commented server configuration file.
