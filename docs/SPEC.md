# go-objstore specification

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

## Purpose

go-objstore is the multi-backend object storage library of the portfolio: one `Storage` interface over local disk, AWS S3, Google Cloud Storage, Azure Blob and the Glacier and Azure Archive tiers.
It is a foundational library. go-xkms, go-trusted-ca, go-quicbaas and go-qrdb consume it for persistent object storage.
It also ships servers (gRPC, REST, QUIC, Unix socket, MCP), a CLI, a C library and client SDKs over the same interface.
Its one first-party dependency is go-enclave, the locked-memory primitive.

## Boundaries

- Owns the storage abstraction, its provider implementations, the facade, the servers and the CLI.
- Owns at-rest encryption through a pluggable interface; it never owns key management.
- Owns the per-object catalog record; the embedder supplies where records are kept.
- Holds credentials and keys in go-enclave locked, zeroized memory; never logs them or stores them in object metadata.
- Takes no portfolio dependency other than go-enclave.
- Never reaches a provider outside the common `Storage` interface; every provider satisfies it completely.
- Never supports MinIO; an S3-compatible endpoint is reached through the `s3` provider's `endpoint` option.
- Never edits another repository; work needed elsewhere is an issue on that repository.

## Features

| Feature | Status | Requirements | Detail |
|---|---|---|---|
| storage-interface | in progress | One `Storage` interface covers configuration, basic, context-aware, metadata, lifecycle and archival operations. Every provider implements all of it with the same behaviour and typed errors. | [docs/storage-interface](storage-interface/architecture.md) Issues: #329. |
| local-provider | shipped | Stores objects on the local filesystem. Listing tolerates concurrent writes and deletes, and an absent directory lists as empty. | [docs/backends](backends/README.md) |
| cloud-providers | shipped | `s3`, `gcs` and `azure` providers use their SDK credential chains, or a credential passed through the `Storage.Configure` credential handle. `s3` reaches any S3-compatible endpoint through its `endpoint` option. | [docs/backends](backends/README.md) Issues: #223. |
| archive-providers | shipped | `glacier` and `azurearchive` serve as archive destinations only, never as primary storage. | [docs/backends](backends/README.md) |
| facade | shipped | The `objstore` package is the single entry point. It validates input once, routes `backend:key` references and builds providers through the factory. | [docs/facade](facade/architecture.md) |
| servers | shipped | gRPC, REST, QUIC, Unix socket and MCP servers expose the interface with TLS/mTLS and pluggable authentication. Settings resolve flags over environment over file over defaults. | [docs/servers](servers/architecture.md) Issues: #238. |
| storagefs | shipped | Wraps any provider in file and directory operations like Go's `os` package. | [docs/storagefs](storagefs/README.md) |
| encryption | in progress | Optional at-rest encryption through the `Encrypter` and `EncrypterFactory` interfaces, with AES-GCM available. Key management is the caller's. | [docs/encryption](encryption/architecture.md) Issues: #243. |
| protected-memory | shipped | Keys and credentials live in go-enclave locked, zeroized memory for their whole lifetime. Protected entry points are additive and the plain ones stay deprecated until a coordinated release. | [docs/protected-memory](protected-memory/architecture.md) |
| lifecycle | in progress | Retention and archival rules delete or archive objects by age and prefix. | [docs/lifecycle](lifecycle/README.md) Issues: #224, #248. |
| replication | in progress | Replicates objects between providers with change detection and a changelog. | [docs/replication](replication/README.md) Issues: #222. |
| cli | shipped | The `objstore` command exposes the interface, lifecycle and replication from a shell. | [docs/cli](cli/cli.md) |
| c-client | shipped | `libobjstore` exposes the interface to C callers through opaque handles. | [docs/c-client](c-client/README.md) |
| sdks | shipped | Client SDKs for Go, Python, Ruby, Rust, TypeScript and C# speak the server APIs. | [api/sdks](../api/sdks/README.md) |
| provider-buckets | shipped | Providers create, list and delete buckets. The consumer is go-quicbaas. | [docs/buckets](buckets/README.md) |
| provider-multipart | shipped | Providers initiate a multipart upload, upload a part, complete it and abort it. The consumer is go-quicbaas. | [docs/buckets](buckets/README.md) |
| configure-credential-handle | shipped | `Storage.Configure` accepts the protected-memory credential handle (go-enclave `enclave.ByteAccess`, the type `pkg/cli` already holds for the backend key and secret) in place of the `map[string]string` credential values. A backend copies the credential out of the handle for the length of the call and never retains the handle. The handle is the credential path for the server archive `DestinationSettings`, the C library and replication policies as well: the servers and the C library move a supplied credential into a handle at the API boundary and destroy it when the call ends, and replication targets take the handle from a credential provider the embedding application supplies when it constructs the replication manager, never persisted, one handle per target (a persisted replication policy refuses a credential in its settings). This replaces the former `Configure(map[string]string)` signature of the `Storage` interface and of every provider and wrapper that implements it. The consumer is the go-qrdb object-storage backend. | [docs/protected-memory](protected-memory/architecture.md) |
| backup-agent | in progress | One backup agent binary, `objstore-backup`, in its own Go module `backup/` inside go-objstore on the xkey pattern (its own go.mod, released with this repository), consuming the Go client SDK (`api/sdks/go`) and the key seam go-xkms implements downward; it is not a separate repository. It talks to the objstore server through that SDK; the server gains only configurable gRPC message limits (`grpc.max_recv_msg_size`, `grpc.max_send_msg_size`). Keys come from go-xkms through the agent's key seam, or from a passphrase through the standalone PBKDF2 provider, so the root module keeps go-enclave as its only first-party dependency. Standards: FastCDC chunking, HMAC-SHA-256 chunk IDs (FIPS 198-1), a compression identifier in the sealed format with only `none` implemented (zstd or gzip is an open decision), AES-256-GCM (SP 800-38D) with HKDF (RFC 5869) subkeys, immutable packs plus index plus snapshot manifests as the snapshot format, restore with end-to-end verify, prune from a separate privileged identity, and a scheduled service with source snapshots. | [docs/backup-agent](backup-agent/README.md) Issues: #219, #220, #221. |
| object-catalog | planned | An optional catalog keeps one record per object: key, object ID, checksum, size, content type, tags, labels, custom metadata, status, the backends that hold a copy (one primary, replicas, an archive copy, each with its own status and the key id and algorithm its `Encrypter` reported, or none for a copy written without one), the retention, archive and replication rules that apply to the object, and its create, modify, access and archive times. The facade writes the record in the same call that writes, copies, moves or deletes the bytes; a call whose record cannot be saved removes the bytes it wrote and returns the error, and a record never names a copy that was not written. Records are found by key, key prefix, tag, status, backend, checksum and key id, in pages, and the catalog reports object count and bytes in total and per backend. With a catalog configured, `lifecycle` and `replication` select objects by their records as well as by age and prefix and record every copy they add or remove; a verify pass re-reads a copy, compares its checksum with the record and marks a mismatch on that copy; a re-encrypt pass moves every copy recorded under one key id, or under none, to another key id through the `EncrypterFactory`, the object readable throughout, and when it has finished no record names the source. The catalog keeps its records through a `CatalogStore` interface the embedding application supplies (get, guarded save, delete, find by a field in pages); go-objstore ships an in-memory one and takes no dependency for it. The catalog records a key id and never a key. One catalog serves one namespace; an embedder with tenants opens one per tenant. Without a catalog configured nothing changes. Acceptance: a put, copy, move and delete each leave the record and the backends in agreement, also when the record save or a byte write fails; every query returns the same records as a full scan; a replicated and an archived object show the copy on its record; a corrupted copy is marked by verify; after a re-encrypt pass every object decrypts under the new key id and none under the old; an object written without an `Encrypter` has no key id on its record and is found by that, and the pass seals it; each shown by a test against `memory` and `local`. | none |
| qrdb-storage-provider | planned | When object storage is configured as a go-qrdb backend storage provider, go-qrdb's storage API uses the go-objstore `Storage` interface and its backends: `local`, `s3`, `gcs` and `azure`, with `glacier` and `azurearchive` as archive destinations only. go-qrdb is the provider seam and consumes go-objstore; go-objstore takes no go-qrdb dependency and keeps go-enclave its only first-party dependency. go-quicbaas owns which go-objstore backend each configuration uses. go-objstore keeps the interface and the backend configuration it already documents ([docs/backends](backends/README.md), [docs/backends](backends/user.md)). | [docs/storage-interface](storage-interface/architecture.md) Issues: #267, #329. |
| public-surface-stability | planned | Every public surface is listed with its version: the `Storage` interface and the `objstore` facade (semantic versioning), the protobuf service and the REST, QUIC, Unix socket and MCP forms of it, the OpenAPI document, the `objstore` command's verbs, flags and output, the C library's header, the client SDKs, and the stored forms this library writes (encrypted object envelope, replication changelog, backup-agent snapshots). Until the platform's version 1 release-candidate freeze any surface may change with no compatibility or migration code. From the freeze: no removal or incompatible change within a major version, additive change only, a deprecation period stated in the release notes, and an upgrade from the previous release tested in CI. Guards, each failing the build on an incompatible change: an exported-API diff, a protobuf breaking-change check, a comparison of the OpenAPI document with the served routes, the cross-protocol conformance suite, and golden stored objects from earlier releases that the current code reads. | Issues: #325. |
| s3-api | planned | An S3-compatible server API in front of the `Storage` interface, so an S3 client reads and writes any configured backend: path-style addressing, request authentication by Signature Version 4, which the S3 protocol fixes and which is not a choice of this stack, the object calls (put, get, head, delete, list with continuation, multipart) and the bucket calls (create, head, list, delete) that common S3 clients and OpenTofu's stock `s3` state backend use, conditional writes with `If-None-Match` so that backend's lock file works, and request checksums. It is one more server beside the existing ones and adds no storage model of its own. Seam: go-quicbaas serves it with tenant authentication and maps an access key to a tenant principal. | Issues: #324. |
| docs-match-main | planned | The SPEC statuses, every `docs/<feature>/` folder, the README, the API and SDK reference and the operator guides describe what main does today. | Issues: #351. |

## Interfaces

- Go SDK: `pkg/objstore` facade, `pkg/common` interfaces, `pkg/factory` ([docs/getting-started.md](getting-started.md)).
- CLI: `objstore` ([docs/cli/cli.md](cli/cli.md)); the portfolio surface is in handbook `software/docs/11-cli-surface.md`.
- Servers: gRPC, REST, QUIC, Unix socket, MCP ([docs/servers/architecture.md](servers/architecture.md), [api/](../api/)).
- C API: `libobjstore` ([docs/c-client](c-client/README.md)).
- Configuration: [docs/configuration](configuration/README.md).

## Release criteria

- Every provider passes the common interface tests and its integration target.
- The module builds on Go 1.27.4 with go-enclave as the only first-party dependency.
- Every server binary resolves settings through the shared configuration layer.
- No credential or key appears in a log line or in object metadata.
- Every row above is shipped, plus every seam row go-trusted-platform's SPEC names on this project, with the API stable.
- CHANGELOG.md carries a section for the release.
