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

## Next

- **storage-interface** — every provider behaves the same: metadata on put, a failed put leaves no object, delimiter listing — [#329](../../issues/329) — open

## Later

- **object-catalog** — one record per object with its copies, rules, key id and queries; lifecycle, replication, verify and re-encrypt act on it; records kept through a store the embedder supplies — [#342](../../issues/342) — open
- **qrdb-storage-provider** — go-objstore backends serve as a go-qrdb backend storage provider, configured per backend by go-quicbaas; waits on a Software-seated lane (P2) — [#329](../../issues/329) — open
- **public-surface-stability** — the interface, the server APIs, the CLI, the C library, the SDKs and the stored forms listed with versions; additive-only from the platform's version 1 freeze; guarded by API and protobuf diffs, the conformance suite and golden stored objects — [#325](../../issues/325) — open
- **s3-api** — an S3-compatible server API in front of the `Storage` interface (path-style addressing, Signature Version 4, conditional writes), served to tenants by go-quicbaas — [#324](../../issues/324) — open
- **provider-capabilities** — one capability descriptor per provider, agreeing with the optional interfaces it implements — [docs/provider-capabilities](docs/provider-capabilities/README.md) — open
- **provider-errors** — every provider's SDK errors mapped to the `common` sentinels; no provider SDK type in an exported identifier — [docs/provider-errors](docs/provider-errors/README.md) — open
- **provider-registration** — a provider added from another Go module with no edit here; concurrent-safe registry, a disabled tag named in the error — [docs/provider-registration](docs/provider-registration/README.md) — open
- **provider-conformance** — one exported conformance suite: emulators on every pull request, a separately named cloud acceptance when an account is configured — [docs/provider-conformance](docs/provider-conformance/README.md) — open
- **provider-credential-source** — every provider takes its credential from a source the embedding application supplies; no static key needed — [docs/provider-credential-source](docs/provider-credential-source/README.md) — open
- **crypto-parameters** — certificate key type, AEAD, KDF and TLS floor as parameters; hybrid groups by default — [docs/crypto-parameters](docs/crypto-parameters/README.md) — blocked: built when a project that depends on it needs it

## Future

None.

## Dependencies

- Upstream: go-enclave v0.11.1-alpha and Go 1.27.4 adopted; go-enclave v0.13.5-alpha to adopt ([#334](../../issues/334)).
- Downstream: go-xkms, go-trusted-ca, go-quicbaas and go-qrdb consume this library; go-qrdb waits on **qrdb-storage-provider**.
- Standards watch: none pinned.
