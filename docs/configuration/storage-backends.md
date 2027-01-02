# Storage Backend Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2027-01-02
> Conflicts with this document are defects. Fix them here first.

Configuration reference for all supported storage backends.

## How a backend is configured

A backend takes two values, both from Go code:

- **Settings**, a `map[string]string`. Every value is a string, a boolean is `"true"`. A key that the backend does not read is ignored without an error, so a misspelled optional key has no effect.
- **Credentials**, a `common.Credentials` whose `Key` and `Secret` are go-enclave handles (`enclave.ByteAccess`).

Pass them to `factory.NewStorage`, to `factory.NewArchiver` for an archive destination, or to the facade as `objstore.BackendConfig`. The server binaries carry only `path` to the backend (see [Configuration](README.md)).

A credential never goes in the settings. Each backend refuses the keys `accessKey`, `accessKeyId`, `secretKey`, `secretAccessKey`, `accountKey`, `sasToken` and `sessionToken` with `common.ErrCredentialInSettings`, in any letter case and with or without `_` and `-`.

The examples below use these imports:

```go
import (
	"github.com/jeremyhahn/go-enclave"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)
```

### Setting of every storage backend

- `multipartExpiry` - Go duration after which an open multipart upload counts as aborted (default: `168h`). `UploadPart` and `CompleteMultipartUpload` then return `common.ErrUploadNotFound`. On `s3` only `CompleteMultipartUpload` checks it: an expired upload still accepts parts, and the service keeps and bills them until `AbortMultipartUpload` or a lifecycle rule of the bucket removes the upload. See [Buckets](../buckets/README.md). The archive-only backends do not read it.

## Local Filesystem

**Backend Type**: `local`

### Required Settings
- `path` - Directory for object storage. It is created with mode 0750 when it does not exist. Without it `Configure` returns `common.ErrPathNotSet`.

### Optional Settings
- `bucketRoot` - Directory that holds the buckets; bucket operations need it
- `lifecycleManagerType`, `lifecyclePolicyFile`, `runLifecycle` - see [Lifecycle](lifecycle.md)

### Credentials
None. Filesystem permissions control access.

### Example
```go
storage, err := factory.NewStorage("local", map[string]string{
	"path": "/var/lib/objstore/data",
}, common.Credentials{})
```

## Memory

**Backend Type**: `memory`

No required settings and no credentials. The contents are lost when the process exits.

## Amazon S3

**Backend Type**: `s3`

### Required Settings
- `bucket` - S3 bucket name. Without it `Configure` returns `common.ErrBucketNotSet`.
- `region` - AWS region, for example `us-east-1`. `Configure` does not check it: without it the SDK takes the region from its environment (`AWS_REGION`), and requests fail when there is none. Creating a bucket outside `us-east-1` needs this setting: `CreateBucket` sends only the configured `region` as the location of the bucket, never the region from the environment.

### Optional Settings
- `endpoint` - Custom endpoint URL, for an S3-compatible service
- `forcePathStyle` - `"true"` selects path-style addressing. It is read only when `endpoint` is set.

### Credentials
- `Key` (access key) and `Secret` (secret key) give static credentials. With only one of them, `Configure` returns `common.ErrAccessKeyNotSet` or `common.ErrSecretKeyNotSet`.
- With both nil the AWS SDK uses its default credential chain: environment variables (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`), the shared credentials file (`~/.aws/credentials`), then the IAM role of the container or instance.

### Example
```go
storage, err := factory.NewStorage("s3", map[string]string{
	"region": "us-east-1",
	"bucket": "my-application-data",
}, common.Credentials{})
```

### S3-Compatible Services
An S3-compatible service (for example the Floci local emulator) uses the `endpoint` setting. `accessKey` and `secretKey` are handles from `enclave.NewMemory`:

```go
storage, err := factory.NewStorage("s3", map[string]string{
	"region":         "us-east-1",
	"bucket":         "data",
	"endpoint":       "https://s3.example.com:9000",
	"forcePathStyle": "true",
}, common.Credentials{Key: accessKey, Secret: secretKey})
```

## Google Cloud Storage

**Backend Type**: `gcs`

### Required Settings
- `bucket` - GCS bucket name. Without it `Configure` returns `common.ErrBucketNotSet`.

### Optional Settings
- `project` - GCP project ID. Only creating and listing buckets need it; without it they return `common.ErrProjectNotSet`.

### Credentials
`common.Credentials` is not read. The client uses Google Application Default Credentials: the file named by `GOOGLE_APPLICATION_CREDENTIALS`, the gcloud CLI credentials, or the attached service account on GCE and GKE.

### Example
```go
storage, err := factory.NewStorage("gcs", map[string]string{
	"bucket":  "my-gcs-bucket",
	"project": "my-project-123",
}, common.Credentials{})
```

## Azure Blob Storage

**Backend Type**: `azure`

### Required Settings
- `accountName` - Azure storage account name
- `containerName` - Blob container name

### Optional Settings
- `endpoint` - Account URL used instead of `https://<accountName>.blob.core.windows.net`, for Azurite or a custom domain. The container name is appended to it.
- `subscriptionID` and `resourceGroup` - Needed together for lifecycle policies, which use the Azure management API. That API authenticates with the default Azure AD credential, not with the account key.

### Credentials
`Secret` holds the storage account key and is required. Leave `Key` unset and pass the account key in `Secret`: the value of `Key` is not used, but every handle that is set is opened, so a `Key` that is empty or cannot be read makes `Configure` fail. Without `accountName`, `containerName` or `Secret`, `Configure` returns `common.ErrAccountNotSet`. Object operations have no other authentication method: a SAS token, a connection string or a managed identity is not supported.

### Example
```go
accountKey, err := enclave.NewMemory(keyBytes) // keyBytes is the base64 account key; it is wiped
if err != nil {
	return err
}
defer func() { _ = accountKey.Destroy() }() // the backend does not keep the handle

storage, err := factory.NewStorage("azure", map[string]string{
	"accountName":   "mystorageaccount",
	"containerName": "application-data",
}, common.Credentials{Secret: accountKey})
```

## AWS Glacier

**Backend Type**: `glacier`

Archive-only backend for long-term storage.

### Required Settings
- `vaultName` - Glacier vault name. Without it `Configure` returns `common.ErrVaultNotSet`.
- `region` - AWS region. `Configure` does not check it: without it the SDK takes the region from its environment.

### Credentials
`common.Credentials` is not read. The AWS SDK uses its default credential chain.

### Example
```go
archiver, err := factory.NewArchiver("glacier", map[string]string{
	"region":    "us-east-1",
	"vaultName": "long-term-archives",
}, common.Credentials{})
```

### Important Notes
- Write-only from application perspective
- Retrieval requires restore request (hours to days)
- Minimum storage duration charges apply
- Use as lifecycle policy destination only

## Azure Archive

**Backend Type**: `azurearchive`

Archive-only backend that writes to an Azure Blob container. It does not put the blobs in the Archive access tier itself: see the notes below.

### Required Settings
- `accountName` - Azure storage account name
- `containerName` - Container name

### Optional Settings
- `endpoint` - Account URL used instead of `https://<accountName>.blob.core.windows.net`

### Credentials
The same as [Azure Blob Storage](#azure-blob-storage): pass the storage account key in `Secret`, which is required, and leave `Key` unset. A `Key` that is empty or cannot be read makes `Configure` fail.

### Example
```go
archiver, err := factory.NewArchiver("azurearchive", map[string]string{
	"accountName":   "archiveaccount",
	"containerName": "archives",
}, common.Credentials{Secret: accountKey})
```

### Important Notes
- `Put` sets no access tier: a blob is stored in the default tier of the account and billed at its rate. "Archive-only" means that the factory refuses the backend as primary storage, not that the blobs are archived
- To move the blobs to the Archive tier, add a tiering rule to the storage account in Azure
- Only a blob that such a rule has moved needs rehydration (hours) before it is read and is subject to the 180-day minimum storage duration
- Use as lifecycle policy destination only

## Backend Selection Guide

### Development
Use `local` backend for:
- Fast iteration
- No cloud costs
- Simple setup
- Testing

### Production - Hot Data
Use `s3`, `gcs`, or `azure` for:
- Frequently accessed data
- Low-latency requirements
- Standard availability SLAs
- Feature-rich APIs

### Production - Archival
Use `glacier` or `azurearchive` for:
- Long-term retention
- Infrequently accessed data
- Cost optimization
- Compliance requirements

### On-Premises
Use `local`, or `s3` with a custom `endpoint`, for:
- Data sovereignty requirements
- Existing infrastructure
- Air-gapped environments
- Cost control

## Multi-Backend Configuration

The facade serves several backends at the same time:

```go
err := objstore.Initialize(&objstore.FacadeConfig{
	BackendConfigs: map[string]objstore.BackendConfig{
		"primary": {
			Type:     "s3",
			Settings: map[string]string{"region": "us-east-1", "bucket": "hot-data"},
		},
		"local-cache": {
			Type:     "local",
			Settings: map[string]string{"path": "/var/cache/objstore"},
		},
	},
	DefaultBackend: "primary",
})
```

A backend name may hold only lower-case letters, digits and hyphens. `Initialize` does not check this: with another name, such as `local_cache`, it succeeds, and `Backend` and every operation routed to that name return `common.ErrInvalidArgument`.

`glacier` and `azurearchive` cannot be facade backends. Create them with `factory.NewArchiver`.

## Credential Management

- Prefer the role of the platform where the backend supports it: the IAM role of an EC2, ECS or EKS workload for `s3` and `glacier`, the service account of a GCE or GKE workload for `gcs`. In both cases the credentials stay empty.
- `azure` and `azurearchive` always need the account key. Read it from a secret manager, put it in a handle with `enclave.NewMemory` and destroy the handle when the backend is configured.
- Never put a credential in the source code or in the settings.

[Protected Memory](../architecture/protected-memory.md) describes the handles.

## Timeouts, Retries and Connections

No backend has a setting for request timeouts, retries or connection pools. The cloud backends use the defaults of their SDK. To bound an operation, pass a context with a deadline; [Context Support](../architecture/storage-layer.md#context-support) lists what each backend does with it.

## Validation

`Configure` checks the required settings and credentials named above and refuses credential settings. `local` also creates and opens its directory. The cloud backends do not contact the bucket, container or vault: a wrong name, a wrong key or a missing permission shows up at the first operation.
