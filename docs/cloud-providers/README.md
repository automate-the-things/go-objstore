# Cloud Providers

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-28
> Conflicts with this document are defects. Fix them here first.

Three backends store objects in a cloud service. Each is compiled in by its build tag.

| Type | Service | Build tag | Credentials |
|---|---|---|---|
| `s3` | Amazon S3, or an S3-compatible service through `endpoint` | `awss3` | `Key` and `Secret`, or the AWS default chain when both are unset |
| `gcs` | Google Cloud Storage | `gcpstorage` | Application Default Credentials |
| `azure` | Azure Blob Storage | `azureblob` | `Secret` holds the storage account key; there is no default chain |

`Key` and `Secret` are go-enclave handles in the `common.Credentials` passed to `Configure`. A credential in the settings map is refused.

The server binaries cannot configure a cloud backend. For `s3` and `gcs`, use the CLI or the Go library, or embed a server package. For `azure`, use the Go library or embed a server package: the CLI has no flag for the account name, so it cannot open an `azure` store. An embedded server cannot store gRPC, QUIC or raw REST uploads on `s3` ([Uploads to `s3`](../servers/README.md#uploads-to-s3)).

| Topic | Page |
|---|---|
| Settings and examples | [Using storage backends](../backends/user.md#settings) |
| Passing credentials | [Credentials](../backends/README.md#credentials) |
| Buckets | [Buckets](../buckets/README.md) |
| Multipart upload | [Multipart upload](../provider-multipart/README.md) |
