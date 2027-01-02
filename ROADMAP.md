# go-objstore roadmap

> **Status: REFERENCE** · Scope: go-objstore · Last verified: 2026-12-23
> An as-built plan. The issue tracker is the backlog; this orders them.

## Mission

go-objstore is the portfolio's multi-backend object storage library: one interface over local disk, S3, GCS, Azure Blob and archive tiers.
go-xkms, go-trusted-ca, go-quicbaas and go-qrdb consume it.
Its only first-party dependency is go-enclave.

## Milestones

- [Dev complete](../../milestone/1) — release candidate; tagged only after go-trusted-platform and every lower library are dev complete, `-alpha` until then — projected date set by the department plan; open release item: public release readiness, [#113](../../issues/113), needs info

## Complete

- **local-provider** — listing tolerates concurrent writes and deletes — [#130](../../issues/130) — done
- **cloud-providers** — MinIO provider removed; S3-compatible endpoints use `s3` — [#127](../../issues/127) — done
- **archive-providers** — Glacier and Azure Archive as archive destinations — [v0.4.0-alpha](../../releases/tag/v0.4.0-alpha) — done
- **facade** — single validated entry point — [v0.4.0-alpha](../../releases/tag/v0.4.0-alpha) — done
- **servers** — one viper-based configuration layer for every server binary — [#96](../../issues/96) — done
- **storagefs** — filesystem abstraction over providers — [v0.4.0-alpha](../../releases/tag/v0.4.0-alpha) — done
- **protected-memory** — credentials and keys in go-enclave locked memory — [#66](../../issues/66) — done
- **cli** — `objstore` command — [v0.4.0-alpha](../../releases/tag/v0.4.0-alpha) — done
- **c-client** — `libobjstore` C library — [v0.4.0-alpha](../../releases/tag/v0.4.0-alpha) — done
- **sdks** — client SDKs in six languages — [v0.4.0-alpha](../../releases/tag/v0.4.0-alpha) — done
- **provider-buckets** — create, list and delete buckets on every provider, for go-quicbaas — [#151](../../issues/151) — done
- **provider-multipart** — initiate, upload part, complete and abort on every provider, for go-quicbaas — [#151](../../issues/151) — done
- **configure-credential-handle** — `Storage.Configure` takes the go-enclave protected credential handle, also for server archive destinations, the C library and replication targets — [#78](../../issues/78) — done

## Now

- **lifecycle** — `objstore-server` enforces retention and archival rules over every object, with the persistent manager; the single-transport servers take the lifecycle settings — [#224](../../issues/224), [#248](../../issues/248) — in review
- **replication** — `objstore-server` runs replication on a schedule and detects change by content across providers — [#222](../../issues/222) — in review
- **encryption** — an object written at rest reads back with its recorded key, and archiving keeps the encryption metadata — [#243](../../issues/243) — in review
- **backup-agent** — key management commands and a go-xkms key provider behind the key seam — [#221](../../issues/221) — in review
- **release-readiness** — the published tree names nothing internal, and CI keeps it so — [#113](../../issues/113) — open

## Next

- **storage-interface** — every provider behaves the same: metadata on put, a failed put leaves no object, delimiter listing — [#329](../../issues/329) — open
- **backup-agent** — prune and verify refuse a repository under a lifecycle policy; the service runs verify on a schedule — [#384](../../issues/384) — open
- **backup-agent** — the repository store is an objstore server or any provider opened in process, `s3` with its `endpoint` among them — [#391](../../issues/391) — open
- **storage-interface** — an optional capability reads a byte range of an object on every provider — [#382](../../issues/382) — open
- **storage-pool** — one backend chosen from a named pool of backends, for go-qrdb's storage API; its page, a test of the exported surface and the consumer in go-qrdb — [#459](../../issues/459) — open
- **lifecycle** — lifecycle and replication policies kept through a store the embedding application supplies — [#383](../../issues/383) — open

## Later

- **sealed-parts** — an object sealed in parts, so that a byte range is read and authenticated without opening the rest — [#444](../../issues/444) — open
- **file-engine** — a tree of files for several machines over object storage, sealed on the machine that uses it, with records, locks and keys through interfaces the embedder fills; consumer go-qrdb `tenant-file-store` — [#445](../../issues/445) — blocked: **sealed-parts**, [#382](../../issues/382), [#238](../../issues/238)
- **object-versioning** — earlier versions of an object kept, listed, restored and expired, with a retention floor nobody can go under — [#364](../../issues/364) — open
- **s3-api** — an S3-compatible server API in front of the `Storage` interface (path-style addressing, Signature Version 4, conditional writes), served to tenants by go-quicbaas; next after the first cut and object versioning, because tenant backups reach a tenant's bucket through it — [#324](../../issues/324) — open
- **lifecycle-keep-newest** — expiry by age never deletes the newest N backup sets of a prefix, on every backend or refused — [#367](../../issues/367) — open
- **object-catalog** — one record per object with its copies, rules, key id and queries; lifecycle, replication, verify and re-encrypt act on it; records kept through a store the embedder supplies — [#342](../../issues/342) — open
- **qrdb-storage-provider** — go-objstore backends serve as a go-qrdb backend storage provider, configured per backend by go-quicbaas; waits on a Software-seated lane (P2) — [#329](../../issues/329) — open
- **public-surface-stability** — the interface, the server APIs, the CLI, the C library, the SDKs and the stored forms listed with versions; additive-only from the platform's version 1 freeze; guarded by API and protobuf diffs, the conformance suite and golden stored objects — [#325](../../issues/325) — open

## Future

None.

## Dependencies

- Upstream: go-enclave v0.11.1-alpha and Go 1.27.4 adopted; go-enclave v0.13.5-alpha to adopt ([#334](../../issues/334)).
- Downstream: go-xkms, go-trusted-ca, go-quicbaas and go-qrdb consume this library; go-qrdb waits on **qrdb-storage-provider**.
- Standards watch: none pinned.
