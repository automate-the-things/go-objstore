# go-objstore Documentation

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

go-objstore puts one Go interface, `common.Storage`, in front of local disk, memory and cloud object stores, and serves it over several protocols.

## Start here

- [Getting started](getting-started.md): first object from the CLI, a server and the Go library
- [Configuration overview](configuration/README.md): how each component takes its settings, and where each settings page is
- [Specification](SPEC.md): every feature and its status
- [Example programs](../examples/README.md)

## Features

| Feature | Packages | Documents |
|---|---|---|
| Storage interface | `pkg/common` | [Architecture](storage-interface/architecture.md) |
| Storage backends: local, memory, S3, Google Cloud Storage, Azure Blob, Glacier, Azure Archive | `pkg/factory`, `pkg/{local,memory,s3,gcs,azure,glacier,azurearchive}` | [Overview](backends/README.md) · [User guide and settings](backends/user.md) |
| Facade: validation, routing by backend name, errors | `pkg/objstore`, `pkg/validation` | [User guide](facade/user.md) · [Architecture](facade/architecture.md) · [Engineering](facade/engineering.md) |
| Buckets and multipart upload | `pkg/common`, `pkg/factory`, `pkg/objstore` | [Buckets](buckets/README.md) |
| Servers: gRPC, REST, QUIC, MCP, Unix socket | `pkg/server/*` | [Settings](servers/README.md) · [User guide](servers/user.md) · [API on each transport](servers/api.md) · [Architecture](servers/architecture.md) · [Engineering](servers/engineering.md) · [Mutual TLS and roles](configuration/auth.md) |
| StorageFS: filesystem operations over a backend | `pkg/storagefs` | [Overview](storagefs/README.md) · [Architecture](storagefs/architecture.md) · [Engineering](storagefs/engineering.md) |
| Encryption hooks | `pkg/common` | [Architecture](encryption/architecture.md) · [Engineering](encryption/engineering.md) |
| Protected memory for credentials and keys | `common.Credentials`, go-enclave handles | [Architecture](protected-memory/architecture.md) |
| Lifecycle policies | `pkg/common`, each backend | [Overview](lifecycle/README.md) · [User guide](lifecycle/user.md) · [Architecture](lifecycle/architecture.md) |
| Replication | `pkg/replication` | [Overview](replication/README.md) · [Filesystem watcher](replication/engineering.md) |
| Audit logging | `pkg/auditlog`, `pkg/audit` | [Architecture](audit/architecture.md) |
| CLI | `cmd/objstore`, `pkg/cli` | [CLI](cli/cli.md) |
| Backup agent | `backup` | [Backup agent](backup-agent/README.md) |

## Clients

- [C library](c-client/README.md)
- [SDKs](../api/sdks/README.md) for C#, Go, Python, Ruby, Rust and TypeScript

## Development

- [Roadmap](../ROADMAP.md) · [Changelog](../CHANGELOG.md)
- Plans for features not yet built: [S3-compatible server API](plans/324.md), [stable public surface](plans/325.md), [lifecycle expiry](plans/224.md)
- [Testing](testing.md)
- [Standards index](reference/README.md): the standards the code implements
- [Public releasability](release/public-releasability.md)
