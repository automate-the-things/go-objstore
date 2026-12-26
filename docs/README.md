# go-objstore Documentation

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

## Start here

- [Getting started](usage/getting-started.md)
- [Architecture overview](architecture/README.md)
- [Configuration overview](configuration/README.md)
- [Specification](SPEC.md)

## Features

| Feature | Documents |
|---|---|
| Storage backends: local, memory, S3, Google Cloud Storage, Azure Blob, Glacier, Azure Archive | [Backends](backends/README.md) · [Settings](configuration/storage-backends.md) · [Storage layer](architecture/storage-layer.md) |
| Facade | [Facade](facade-migration.md) |
| Buckets and multipart upload | [Buckets](buckets/README.md) |
| Lifecycle policies | [Feature](lifecycle/README.md) · [Configuration](configuration/lifecycle.md) · [Architecture](architecture/lifecycle.md) |
| Replication | [Feature](replication/README.md) · [Filesystem watcher](replication/watchers.md) |
| StorageFS | [Feature](storagefs/README.md) · [Architecture](architecture/storagefs.md) |
| Encryption | [Configuration](configuration/encryption.md) · [Architecture](architecture/encryption.md) |
| Protected memory for credentials and keys | [Protected memory](architecture/protected-memory.md) |
| Audit logging | [Audit](architecture/audit.md) |
| Backup agent | [Backup agent](backup-agent/README.md) |

## Servers

- [Architecture](architecture/servers.md)
- [Keys, environment variables and flags](configuration/servers.md), which includes the Unix socket server
- [Mutual TLS and roles](configuration/auth.md)
- [gRPC](configuration/grpc-server.md) · [REST](configuration/rest-server.md) · [QUIC](configuration/quic-server.md) · [MCP](configuration/mcp-server.md)
- [Deployment](usage/deployment.md)

## Clients

- CLI: [usage](usage/cli.md), [configuration](configuration/cli.md)
- C library: [C API](c_client/README.md)
- SDKs for C#, Go, Python, Ruby, Rust and TypeScript: [api/sdks](../api/sdks/README.md)

## Development

- [Testing](testing.md)
- [Public releasability](release/public-releasability.md)
- [Examples](../examples/README.md)
