# Local Provider

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-28
> Conflicts with this document are defects. Fix them here first.

The `local` backend stores objects as files under one directory of the host. It needs no build tag and no credential, and its only required setting is `path`. It also serves as an archive destination.

- An absent directory lists as empty.
- A listing tolerates objects that are written or deleted while it runs. A paged listing starts again at the first object when the object its token names was deleted between two pages.
- `path` is created when it is missing.

| Topic | Page |
|---|---|
| Settings and examples | [Using storage backends](../backends/user.md#settings) |
| Choosing a backend | [Storage backends](../backends/README.md#choose-a-backend) |
| Lifecycle policies | [Lifecycle](../lifecycle/README.md) |
| Buckets under `bucketRoot` | [Buckets](../buckets/README.md) |
| Multipart upload | [Multipart upload](../provider-multipart/README.md) |
