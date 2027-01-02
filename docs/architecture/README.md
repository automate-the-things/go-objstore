# Architecture Overview

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

go-objstore puts one Go interface, `common.Storage`, in front of local disk, memory and cloud object stores, and serves it over several protocols.

## Components

| Component | Packages | Page |
|---|---|---|
| Storage layer: the `Storage` interface and its backends | `pkg/common`, `pkg/{local,memory,s3,gcs,azure,glacier,azurearchive}` | [Storage layer](storage-layer.md) |
| Buckets and multipart upload | `pkg/common`, `pkg/factory`, `pkg/objstore` | [Buckets](../buckets/README.md) |
| Facade: validation, routing by backend name, errors | `pkg/objstore`, `pkg/validation` | [Facade](../facade-migration.md) |
| Factory: backends by name and settings | `pkg/factory` | [Storage backends](../configuration/storage-backends.md) |
| Servers: gRPC, REST, QUIC, MCP, Unix socket | `pkg/server/*` | [Servers](servers.md) |
| StorageFS: filesystem operations over a backend | `pkg/storagefs` | [StorageFS](storagefs.md) |
| Encryption hooks | `pkg/common` | [Encryption](encryption.md) |
| Lifecycle policies | `pkg/common`, each backend | [Lifecycle](lifecycle.md) |
| Replication | `pkg/replication` | [Replication](../replication/README.md) |
| Audit logging | `pkg/auditlog`, `pkg/audit` | [Audit](audit.md) |
| Secrets in locked memory | go-enclave handles, `common.Credentials` | [Protected memory](protected-memory.md) |
| Public surfaces: versions, compatibility rule, guards | `api/surface`, `internal/surface` | [Public surfaces](surfaces.md) |

## Storage interface

`common.Storage` has 18 methods: 15 of its own for configuration, objects, metadata, listing and archival, and the 3 of `LifecycleManager`. Capabilities that not every backend has are separate interfaces found by type assertion: `BucketManager`, `MultipartUploader`, `ReplicationCapable` and `PathAccessor`.

Glacier and Azure Archive are archive destinations. They implement `Archiver`, not a readable store.

## Data flow

**Write.** The facade validates the key and metadata and picks the backend from a `backend:key` reference. An encrypting wrapper, if the backend has one, encrypts the stream. The backend stores the object and its metadata. Lifecycle policies are not evaluated on write.

**Read.** The backend returns a reader; an encrypting wrapper returns the decrypted stream. The caller closes the reader.

**List.** `ListWithOptions` returns one page and a `NextToken`. Pass the token back to read the next page.

## Boundaries

- Every backend is compiled in by a build tag (`local`, `awss3`, `gcpstorage`, `azureblob`, `glacier`, `azurearchive`); `memory` is always present. A backend that is not compiled in is unknown to the factory.
- A backend package never links the server stacks. `internal/depguard` enforces it ([Audit](audit.md)).
- Loggers, authenticators, authorizers and TLS settings are supplied through `pkg/adapters`.
- The library implements no key management.
