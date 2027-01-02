# Storage Backends

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-10-09
> Conflicts with this document are defects. Fix them here first.

go-objstore provides a unified interface for multiple storage backends, letting you switch between local storage and cloud providers with no code changes.

## Supported Backends

### Local Storage
- **Backend ID**: `local`
- **Configuration**: `{"path": "/path/to/storage"}`
- **Use Case**: Development, testing, local file storage
- **Features**: Full feature support including lifecycle policies
- **Atomic create**: `PutIfAbsent` stores an object only when its key is free, also between processes that share the directory. It needs a file system with hard links; without them it returns `common.ErrNotSupported` and stores nothing. An object is visible for a moment before its metadata, as with a plain put. The call is promised on Linux only. On any other system it returns `common.ErrNotSupported` before it reads the data, so a caller of a server with `write` and without `overwrite` cannot put there.
- **Write names**: a write is refused with a validation error when a directory of the key is a symbolic link inside the root, or when the file system ignores letter case and a directory or the file of the key is stored in another case. Write to the key of the link's target, or in the stored case. Reads follow links, and the root itself may be a link. The comment of `checkWriteName` in `pkg/local/write_name.go` gives the limits of the check.

### Amazon S3
- **Backend ID**: `s3`
- **Configuration**: `{"region": "us-east-1", "bucket": "my-bucket"}`
- **Credentials**: Uses AWS SDK credential chain (env vars, ~/.aws/credentials, IAM roles)
- **Features**: Full S3 API support, lifecycle policies
- **Atomic create**: `PutIfAbsent` is one `PutObject` with `If-None-Match: *`, and the service decides. With a custom `endpoint` it returns `common.ErrNotSupported` and stores nothing, unless the setting [`endpointConditionalPut`](../configuration/storage-backends.md#conditional-puts-on-a-custom-endpoint) is `"true"`. A conflict with another request for the key returns `common.ErrUnavailable`; try again then.

### Google Cloud Storage (GCS)
- **Backend ID**: `gcs`
- **Configuration**: `{"bucket": "my-gcs-bucket"}`
- **Credentials**: Uses Google Application Default Credentials
- **Features**: Full GCS API support, lifecycle policies

### Azure Blob Storage
- **Backend ID**: `azure`
- **Configuration**: `{"accountName": "myaccount", "containerName": "mycontainer"}`
- **Credentials**: the account key is passed as `common.Credentials{Secret: handle}`, never in the settings map
- **Features**: Full Azure Blob API support, lifecycle policies

## Archive-Only Backends

These backends can only be used as archive destinations, not as primary storage:

### AWS Glacier
- **Backend ID**: `glacier`
- **Configuration**: `{"region": "us-east-1", "vault": "my-vault"}`
- **Use Case**: Long-term archival storage
- **Retrieval**: Requires restore process before access

### Azure Archive
- **Backend ID**: `azure-archive`
- **Configuration**: `{"accountName": "myaccount", "containerName": "archive"}`
- **Credentials**: the account key is passed as `common.Credentials{Secret: handle}`, never in the settings map
- **Use Case**: Cost-effective long-term storage
- **Access Tier**: Archive tier with delayed retrieval

## Atomic Create

`common.ConditionalPutter` is an optional capability: `PutIfAbsent` stores an object and its metadata only when the key has no object, and returns `common.ErrAlreadyExists` otherwise. `local` (on Linux), `memory` and `s3` have it. The encrypted wrapper of the facade has it when the backend it wraps does. `objstore.PutIfAbsent` returns `common.ErrNotSupported` for a backend without it, before it reads the data.

The servers use it for callers that may write but not overwrite: [auth](../configuration/auth.md#actions).

## Usage Examples

### Creating a Backend

```go
import "go-objstore/pkg/factory"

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
```

Credentials are go-enclave handles (`enclave.ByteAccess`), never settings
values: an `accessKey`, `secretKey` or `accountKey` entry in the map is rejected
with `common.ErrCredentialInSettings`. S3 reads `Key` (access key) and `Secret`
(secret key); Azure reads `Secret` (account key). A nil field uses the SDK's
default credential chain. See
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

1. **Use environment variables** for credentials rather than hardcoding
2. **Validate configuration** before creating storage backend
3. **Handle errors** from Configure() method
4. **Test connectivity** after backend creation
5. **Use appropriate backend** for your durability and cost requirements

## Error Handling

```go
storage, err := factory.NewStorage("s3", config, creds)
if err != nil {
    if strings.Contains(err.Error(), "credentials") {
        // Handle credential errors
    }
    if strings.Contains(err.Error(), "bucket") {
        // Handle bucket configuration errors
    }
}
```

## Thread Safety

All backend implementations are thread-safe and can be used concurrently from multiple goroutines.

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
