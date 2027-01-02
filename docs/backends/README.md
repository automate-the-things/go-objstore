# Storage Backends

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2027-01-02
> Conflicts with this document are defects. Fix them here first.

go-objstore provides a unified interface for multiple storage backends, letting you switch between local storage and cloud providers with no code changes.

## Supported Backends

### Local Storage
- **Backend ID**: `local`
- **Configuration**: `{"path": "/path/to/storage"}`
- **Required**: `path`; a missing one returns `common.ErrPathNotSet`
- **Use Case**: Development, testing, local file storage
- **Features**: Full feature support including lifecycle policies

### Memory
- **Backend ID**: `memory`
- **Configuration**: `{}` (no required settings)
- **Use Case**: In-process storage for tests and caches; contents are lost when the process exits
- **Features**: Same `Storage` interface as the other backends, held in process memory

### Amazon S3
- **Backend ID**: `s3`
- **Configuration**: `{"region": "us-east-1", "bucket": "my-bucket"}` (optional: `endpoint`, `forcePathStyle`)
- **Required**: `bucket`; a missing one returns `common.ErrBucketNotSet`. Without `region` the SDK takes the region from its environment
- **Credentials**: `common.Credentials{Key: accessKey, Secret: secretKey}`; with both nil the AWS SDK credential chain (env vars, ~/.aws/credentials, IAM roles)
- **Features**: Full S3 API support, lifecycle policies

### Google Cloud Storage (GCS)
- **Backend ID**: `gcs`
- **Configuration**: `{"bucket": "my-gcs-bucket"}` (optional: `project`)
- **Required**: `bucket`; a missing one returns `common.ErrBucketNotSet`
- **Credentials**: Uses Google Application Default Credentials
- **Features**: Full GCS API support, lifecycle policies

### Azure Blob Storage
- **Backend ID**: `azure`
- **Configuration**: `{"accountName": "myaccount", "containerName": "mycontainer"}` (optional: `endpoint`, and `subscriptionID` with `resourceGroup` for lifecycle policies)
- **Required**: `accountName`, `containerName` and the account key in `Credentials.Secret`; a missing one returns `common.ErrAccountNotSet`
- **Credentials**: the account key is passed as `common.Credentials{Secret: handle}`, never in the settings map
- **Features**: Full Azure Blob API support, lifecycle policies (through Azure AD, when `subscriptionID` and `resourceGroup` are set)

## Archive-Only Backends

These backends can only be used as archive destinations, not as primary storage:

### AWS Glacier
- **Backend ID**: `glacier`
- **Configuration**: `{"region": "us-east-1", "vaultName": "my-vault"}`
- **Required**: `vaultName`; a missing one returns `common.ErrVaultNotSet`. Without `region` the SDK takes the region from its environment
- **Credentials**: the AWS SDK credential chain only; `common.Credentials` is not read
- **Use Case**: Long-term archival storage
- **Retrieval**: Requires restore process before access

### Azure Archive
- **Backend ID**: `azurearchive`
- **Configuration**: `{"accountName": "myaccount", "containerName": "archive"}` (optional: `endpoint`)
- **Required**: `accountName`, `containerName` and the account key in `Credentials.Secret`; a missing one returns `common.ErrAccountNotSet`
- **Credentials**: the account key is passed as `common.Credentials{Secret: handle}`, never in the settings map
- **Use Case**: Cost-effective long-term storage
- **Access Tier**: the default tier of the account; the Archive tier needs a separate tiering rule, see [Azure Archive](../configuration/storage-backends.md#azure-archive)

## Build tags

`local` and `memory` are always registered. The other backends are registered
with the factory only when the binary is built with their tag:

| Backend ID | Build tag |
|------------|-----------|
| `s3` | `awss3` |
| `gcs` | `gcpstorage` |
| `azure` | `azureblob` |
| `glacier` | `glacier` |
| `azurearchive` | `azurearchive` |

`factory.NewStorage` returns `factory.ErrUnknownBackend` for `s3`, `gcs` or
`azure` when its tag was not set. `glacier` and `azurearchive` are archive-only:
`factory.NewStorage` returns `factory.ErrArchiveOnlyBackend` for them whatever
the tags, and `factory.NewArchiver` returns `factory.ErrUnknownArchiver` for one
whose tag was not set.

## Usage Examples

### Creating a Backend

```go
import (
    "github.com/jeremyhahn/go-objstore/pkg/common"
    "github.com/jeremyhahn/go-objstore/pkg/factory"
)

// Local storage
storage, err := factory.NewStorage("local", map[string]string{
    "path": "/var/data",
}, common.Credentials{})

// S3
storage, err := factory.NewStorage("s3", map[string]string{
    "region": "us-east-1",
    "bucket": "my-bucket",
}, common.Credentials{})

// GCS
storage, err := factory.NewStorage("gcs", map[string]string{
    "bucket": "my-gcs-bucket",
}, common.Credentials{})

// Azure
storage, err := factory.NewStorage("azure", map[string]string{
    "accountName": "myaccount",
    "containerName": "mycontainer",
}, common.Credentials{Secret: accountKey}) // accountKey is an enclave.ByteAccess

// Glacier, an archive destination
archiver, err := factory.NewArchiver("glacier", map[string]string{
    "region":    "us-east-1",
    "vaultName": "my-vault",
}, common.Credentials{})
```

[Storage backend configuration](../configuration/storage-backends.md) lists every setting.

Credentials are go-enclave handles (`enclave.ByteAccess`), never settings
values: an `accessKey`, `secretKey` or `accountKey` entry in the map is rejected
with `common.ErrCredentialInSettings`. S3 reads `Key` (access key) and `Secret`
(secret key): with both nil it uses the SDK's default credential chain, and with
only one of them set it returns `common.ErrAccessKeyNotSet` or
`common.ErrSecretKeyNotSet`. Azure and Azure Archive read `Secret` (account key)
and require it. See
[Protected Memory](../architecture/protected-memory.md).

The handle is the credential path wherever a credential is accepted:

- **Go API:** pass `common.Credentials` to `Configure` and the factory.
- **Server archive:** the REST, gRPC, QUIC, unix and MCP servers still accept
  credential entries in `destination_settings`; at the API boundary they are
  moved into a handle that is destroyed when the call ends, and the backend's
  settings hold no credential. The wire format is unchanged.
- **C library:** `ObjstoreNewStorageWithCredentials` takes the key and secret as
  buffers and copies them into a handle for the call. The caller wipes its own
  buffers. See the [C client](../c_client/README.md).
- **Replication policies:** persisted policies hold no credential and
  `AddPolicy` refuses one in their settings; the embedding application supplies
  a `replication.CredentialProvider` that yields a handle per target at sync
  time, and without one the SDK default chain applies. See
  [Replication](../replication/README.md).

### Basic Operations

All backends implement the same `Storage` interface:

```go
// Store data
err := storage.Put("path/to/file.txt", bytes.NewReader(data))

// Retrieve data
reader, err := storage.Get("path/to/file.txt")
defer reader.Close()
data, _ := io.ReadAll(reader)

// Delete data
err := storage.Delete("path/to/file.txt")

// List keys with prefix
keys, err := storage.List("path/to/")
```

### Differences between backends

The table covers the methods of the `Storage` interface:

| Behavior | `local` | `memory` | `s3` | `gcs` | `azure` |
|----------|---------|----------|------|-------|---------|
| `PutWithMetadata` keeps the metadata | yes | yes | yes | no | no |
| `Delete` of a missing key returns | `ErrKeyNotFound` | `ErrKeyNotFound` | nil | SDK error | SDK error |
| `GetMetadata` of a missing key returns | `ErrMetadataNotFound` | `ErrMetadataNotFound` | `ErrKeyNotFound` | `ErrKeyNotFound` | `ErrKeyNotFound` |
| A cancelled context matches `context.Canceled` | yes | yes | no | yes, but `GetMetadata` returns no error | yes |

The bucket and multipart methods are not in the table. On every backend, `s3`
included, they return an error that matches `context.Canceled` when the context
is already cancelled at the call and the configuration and the arguments passed
validation. Some checks run before the context is looked at and return their own
error, whatever the context: those of the key, the prefix, the bucket name, the
part number and the metadata of a new upload, and of the `bucketRoot` setting of
`local` and the `project` setting of `gcs` in `ListBuckets`. Others run later:
`CompleteMultipartUpload` looks at the context before it checks the parts and
the upload ID, so with a cancelled context it returns the context error for
invalid ones too.

On `gcs` and `azure`, call `UpdateMetadata` after the write to store metadata.
[Context Support](../architecture/storage-layer.md#context-support) and
[Error Handling](../architecture/storage-layer.md#error-handling) have the
details.

## Backend Selection Guide

| Backend | Cost | Speed | Durability | Use Case |
|---------|------|-------|------------|----------|
| Local | Low | Fastest | Single machine | Development, testing |
| S3 | Medium | Fast | 99.999999999% | Production, general purpose |
| GCS | Medium | Fast | 99.999999999% | Production, Google Cloud |
| Azure | Medium | Fast | High | Production, Azure ecosystem |
| Glacier | Lowest | Slow (hours) | 99.999999999% | Long-term archive |
| Azure Archive | Lowest | Slow (hours) | High | Long-term archive |

## Configuration Best Practices

1. **Pass credentials as handles** in `common.Credentials`, never in the settings map (a credential entry there returns `common.ErrCredentialInSettings`)
2. **Validate configuration** before creating storage backend
3. **Handle errors** from Configure() method
4. **Use appropriate backend** for your durability and cost requirements

## Error Handling

Errors are typed: compare them with `errors.Is`, never by their text.

```go
storage, err := factory.NewStorage(backendType, settings, creds)
switch {
case errors.Is(err, factory.ErrUnknownBackend):
    // backend ID not registered (unknown, or built without its tag)
    return err
case errors.Is(err, factory.ErrArchiveOnlyBackend):
    // glacier and azurearchive are archive destinations, not storage
    return err
case errors.Is(err, common.ErrCredentialInSettings):
    // a credential was put in the settings map; pass it in common.Credentials
    return err
case errors.Is(err, common.ErrPathNotSet),
    errors.Is(err, common.ErrBucketNotSet),
    errors.Is(err, common.ErrAccountNotSet):
    // a required setting (or the Azure account key) is missing
    return err
case err != nil:
    // other configuration or client error
    return err
}

reader, err := storage.Get("path/to/file.txt")
if errors.Is(err, common.ErrKeyNotFound) {
    // no object at this key
    return err
}
if err != nil {
    return err
}
defer reader.Close()
```

## Thread Safety

The object operations of every backend can be used concurrently from multiple
goroutines once `Configure` has returned. `Configure` and the setters are not
safe to call while the backend is in use, and one `*common.Metadata` must not be
passed to concurrent calls. See
[Thread Safety](../architecture/storage-layer.md#thread-safety) for each backend.

## Resource Cleanup

Backends don't require explicit cleanup, but ensure you close all readers returned by `Get()`:

```go
reader, err := storage.Get(key)
if err != nil {
    return err
}
defer reader.Close()  // Always close readers

data, err := io.ReadAll(reader)
```

## See Also

- [Lifecycle Policies](../lifecycle/README.md)
- [StorageFS Filesystem Abstraction](../storagefs/README.md)
