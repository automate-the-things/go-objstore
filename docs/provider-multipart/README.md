# Multipart Upload

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-28
> Conflicts with this document are defects. Fix them here first.

A backend that implements `common.MultipartUploader` uploads one object in parts. `local`, `memory`, `s3`, `gcs` and `azure` do; `glacier` and `azurearchive` do not. It is a Go API: no server and no CLI command exposes it.

1. `InitiateMultipartUpload` returns an upload ID.
2. `UploadPart` stores one part. Keep the `ETag` it returns.
3. `CompleteMultipartUpload` makes the whole object appear, or nothing. `AbortMultipartUpload` drops the upload instead.

An upload left open expires after `multipartExpiry`, `168h` by default. Call `AbortExpiredMultipartUploads` periodically to remove expired uploads.

The details are on the page shared with bucket management:

| Topic | Section |
|---|---|
| Interface and types | [Interfaces](../buckets/README.md#interfaces) |
| Where each backend keeps upload state | [Backends](../buckets/README.md#backends) |
| Part limits, errors and cleanup | [Rules](../buckets/README.md#rules) |
| Facade calls and an example | [Facade](../buckets/README.md#facade) |
