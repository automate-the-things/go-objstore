# go-objstore Documentation

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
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
| Local provider | `pkg/local` | [Local provider](local-provider/README.md) |
| Cloud providers: S3, Google Cloud Storage, Azure Blob | `pkg/{s3,gcs,azure}` | [Cloud providers](cloud-providers/README.md) |
| Archive providers: Glacier, Azure Archive | `pkg/{glacier,azurearchive}` | [Archive providers](archive-providers/README.md) |
| All backends, `memory` included: choice, settings, credentials | `pkg/factory`, `pkg/memory` | [Overview](backends/README.md) · [User guide and settings](backends/user.md) |
| Volume pool: picks one backend of a named pool for each new object (Go only) | `pkg/pool` | [Overview](backends/README.md) |
| Facade: validation, routing by backend name, errors | `pkg/objstore`, `pkg/validation` | [User guide](facade/user.md) · [Architecture](facade/architecture.md) · [Engineering](facade/engineering.md) |
| Buckets | `pkg/common`, `pkg/factory`, `pkg/objstore` | [Buckets](buckets/README.md) |
| Multipart upload | `pkg/common`, `pkg/objstore` | [Multipart upload](provider-multipart/README.md) |
| Servers: gRPC, REST, QUIC, MCP, Unix socket | `pkg/server/*`, `pkg/adapters` | [Settings](servers/README.md) · [User guide](servers/user.md) · [API on each transport](servers/api.md) · [Architecture](servers/architecture.md) · [Engineering](servers/engineering.md) · [Mutual TLS and roles](configuration/auth.md) |
| StorageFS: filesystem operations over a backend | `pkg/storagefs` | [Overview](storagefs/README.md) · [Architecture](storagefs/architecture.md) · [Engineering](storagefs/engineering.md) |
| Encryption hooks | `pkg/common` | [Architecture](encryption/architecture.md) · [Engineering](encryption/engineering.md) |
| Credential handle of `Configure` | `pkg/common`, each backend | [Credential handle](configure-credential-handle/README.md) |
| Protected memory for credentials and keys | `pkg/cli`, `pkg/adapters`, go-enclave | [Architecture](protected-memory/architecture.md) |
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
- Plans for work not yet complete: [S3-compatible server API](plans/324.md), [stable public surface](plans/325.md), [lifecycle passes in the servers](plans/224.md), [keeping the newest backup sets](plans/367.md), [server write permissions](plans/238.md)
- [Testing](testing.md)
- [Standards index](reference/README.md): the standards the code implements
- [Public releasability](release/public-releasability.md)
