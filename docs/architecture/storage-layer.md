# Storage Layer Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2027-01-02
> Conflicts with this document are defects. Fix them here first.

The storage layer provides a unified interface for object storage operations across different backends. This document describes the interface design, backend implementations, and key concepts.

## Storage Interface

The `Storage` interface embeds `LifecycleManager` and has 18 methods: 15 declared in `pkg/common/storage.go` and the 3 of the embedded `LifecycleManager` (`pkg/common/lifecycle.go`). Besides `Configure`, they fall into five categories, and each method is listed once:

### Configuration
- `Configure` - Initialize backend with settings and credentials

### Basic Operations
- `Put` - Store an object
- `Get` - Retrieve an object
- `Delete` - Remove an object
- `List` - List objects with a prefix

### Context-Aware Operations
Context-aware versions of basic operations that support cancellation and timeouts:
- `PutWithContext`
- `GetWithContext`
- `DeleteWithContext`
- `ListWithContext`

### Metadata Operations
- `PutWithMetadata` - Store an object with metadata
- `GetMetadata` - Retrieve only object metadata
- `UpdateMetadata` - Modify existing metadata

### Lifecycle Management (Embedded)
- `AddPolicy` - Add a retention or archival policy
- `RemovePolicy` - Remove an existing policy
- `GetPolicies` - Retrieve all policies

### Advanced Operations
- `Exists` - Check if an object exists without retrieving it
- `ListWithOptions` - Advanced listing with pagination, delimiters, and filtering
- `Archive` - Copy an object to an `Archiver` destination

All backends implement the complete interface, ensuring consistent behavior across different storage systems.

## Backend Implementations

### Local Filesystem
Stores objects as files in a directory tree. Simple, fast, and useful for development and testing. Supports all operations; metadata is stored in a sidecar file next to the object.

### Amazon S3
Integrates with AWS S3 and S3-compatible services through the `endpoint` option. Uses the AWS SDK for Go v1. Supports all S3 features including metadata, multipart uploads, and lifecycle policies.

### Google Cloud Storage
Integrates with GCS using the official Google Cloud client library. Supports GCS-specific features like storage classes and Cloud IAM integration.

### Azure Blob Storage
Integrates with Azure Blob Storage using the Azure SDK for Go. Supports blob metadata, access tiers, and Azure-specific authentication methods.

### Archive Backends
AWS Glacier and Azure Archive are append-only backends used as lifecycle policy destinations. Objects written to these backends cannot be retrieved immediately and have different cost characteristics.

They are not primary storage. `factory.NewStorage` refuses the types `glacier` and `azurearchive` with `factory.ErrArchiveOnlyBackend`, and `factory.ListStorageBackends` and `factory.IsStorageBackendRegistered` leave them out. They are reached only as `Archiver` destinations, through `factory.NewArchiver` (registered with `factory.RegisterArchiver`).

### Build tags
The factory registers a backend only when its file is compiled in (`pkg/factory/factory_*.go`):
- `local` - always present, no tag (storage and archiver)
- `memory` - always present, no tag
- `s3` - build tag `awss3`
- `gcs` - build tag `gcpstorage`
- `azure` - build tag `azureblob`
- `glacier` - build tag `glacier` (archiver only)
- `azurearchive` - build tag `azurearchive` (archiver only)

Leaving a tag out reduces binary size and attack surface; the factory then reports the type as not registered.

## Key Concepts

### Object Keys
All backends use string keys to identify objects. Keys can contain path separators to create hierarchical namespaces, though the underlying storage is flat.

### Metadata
Each object can have associated metadata:
- Content-Type (MIME type)
- Content-Encoding (compression applied)
- Size in bytes
- Last modified timestamp
- ETag for versioning and caching
- Custom key-value pairs

What a backend does with it differs:
- `PutWithMetadata`: `local`, `memory` and `s3` store the content type, content encoding and custom pairs. `gcs` and `azure` do not: they write the object and drop the metadata without an error. A caller that needs it there calls `UpdateMetadata` after the write.
- `UpdateMetadata`: all five replace the stored content type, content encoding and custom pairs. `local` keeps the `at_rest_encryption_*` pairs it wrote itself and ignores pairs of the caller with that prefix.
- `ListWithOptions`: `local` and `memory` return the full metadata of each object, `s3` its size, ETag and modification time, and `gcs` and `azure` leave `Metadata` nil. When `local` cannot read or parse an object's sidecar file, or finds none, the listing still succeeds and gives the file's size and modification time and an ETag made from them, without content type, content encoding or custom pairs. A caller that must tell these states apart calls `GetMetadata`: it returns `ErrMetadataNotFound` without a sidecar file, and the filesystem or JSON error when the file cannot be read or parsed.
- `s3` returns the names of custom pairs in lower case.

### Readers and Writers
Read operations return `io.ReadCloser` interfaces. Callers must close readers to release resources. Write operations accept `io.Reader` interfaces, allowing streaming of large objects without loading them fully into memory.

### Context Support
A context that is already cancelled or past its deadline makes every context-aware operation fail, with one exception: `GetMetadata` on `gcs`, which returns empty metadata and a nil error. How far cancellation reaches after the start, and which error it gives, depends on the backend:

| Backend | When the context is checked | Error |
|---------|-----------------------------|-------|
| `local` | before the operation starts, and at each entry while listing; not while an object is copied | matches `context.Canceled` or `context.DeadlineExceeded` |
| `memory` | before the operation starts only | matches `context.Canceled` or `context.DeadlineExceeded` |
| `s3` | by the SDK, for the whole request | the SDK error with the code `RequestCanceled`; `errors.Is` does **not** match the context error |
| `gcs` | by the SDK, for the whole request | matches `context.Canceled` or `context.DeadlineExceeded` |
| `azure` | by the SDK, for the whole request | matches `context.Canceled` or `context.DeadlineExceeded` |

The `s3` row holds for the methods of `Storage`. The bucket and multipart methods of `s3` check the context before they send a request: when it is already cancelled or past its deadline, their error matches `context.Canceled` or `context.DeadlineExceeded`. A cancellation during the request gives the SDK error there too.

A `local` write whose context is cancelled during the copy runs to its end: the object and its metadata are stored and the error is nil. Only the encrypter of a store with at-rest encryption, which gets the context too, can stop it earlier.

A caller that must work on every backend checks its own `ctx.Err()` after a failure. The basic operations (`Put`, `Get`, `Delete`, `List`) take no context and cannot be cancelled.

### Error Handling
Where a backend normalizes a failure, it returns or wraps a sentinel of `pkg/common/errors.go`, which a caller matches with `errors.Is`. The `local`, `memory`, `s3`, `gcs` and `azure` backends normalize only these:

| Sentinel | Returned by | When |
|----------|-------------|------|
| `ErrKeyNotFound` | all five | a read or metadata update names a missing object |
| `ErrMetadataNotFound` | `local`, `memory` | `GetMetadata` finds none, which on `local` includes an object without a sidecar file; `s3`, `gcs` and `azure` return `ErrKeyNotFound` for a missing object |
| `ErrInvalidArgument` | all five | the key of a `Put`, `Get` or `Delete`, a bucket name or a multipart parameter is invalid, or a credential is in the settings map |
| `ErrBucketNotFound` | all five | a bucket operation names a missing bucket; of the object operations only `Get`, `GetWithContext` and `UpdateMetadata` on `s3` return it |
| `ErrAlreadyExists` | all five | a bucket being created already exists (`ErrBucketAlreadyExists`, which wraps it) |
| `ErrBucketNotEmpty` | all five | a bucket being deleted holds objects or uploads when it is checked; see [Deleting a bucket](#deleting-a-bucket) for writes that run at the same time |
| `ErrUploadNotFound` | all five | the multipart upload is unknown or finished, or has expired: `UploadPart` and `CompleteMultipartUpload` report an expired upload, on `s3` only `CompleteMultipartUpload`. An expired upload can still be aborted |
| `ErrNotSupported` | `gcs`, `azure` | the backend's client lacks a bucket or multipart capability |
| `ErrNotConfigured` | `azure` | `Put`, `Get`, `Delete` or `List` is called before `Configure` succeeds |

A missing required setting has its own sentinel. `ErrPathNotSet`, `ErrBucketNotSet` and `ErrAccountNotSet` do not match `ErrInvalidArgument`; `ErrBucketRootNotSet` and `ErrProjectNotSet` do.

No backend maps its failures to `ErrPermissionDenied`, `ErrUnauthenticated`, `ErrResourceExhausted` or `ErrUnavailable`. When the service refuses an object or bucket operation, or is unavailable, the caller gets:

| Backend | Permission refused | Service or disk not available |
|---------|--------------------|-------------------------------|
| `local` | the filesystem error, which matches `fs.ErrPermission` | the filesystem error |
| `memory` | does not occur | does not occur |
| `s3` | the SDK error, for example with the code `AccessDenied` | the SDK error, after the SDK's own retries |
| `gcs` | the SDK error, but `GetMetadata` returns no error | the SDK error, but `GetMetadata` returns no error |
| `azure` | the SDK error | the SDK error |

The table does not cover the lifecycle policy calls. On `azure`, when the lookup of the account's management policy fails for any reason, `GetPolicies` returns an empty list and a nil error, and `RemovePolicy` returns nil and removes nothing. An empty list there does not prove that no policy is set.

Every other failure of an object or bucket operation also surfaces as the SDK or filesystem error. Deleting a missing key is not uniform: `s3` succeeds, `local` and `memory` return `ErrKeyNotFound`, and `gcs` and `azure` return the SDK error. `GetMetadata` on `gcs` reports only a missing object: after any other failure it returns empty metadata and a nil error.

### Deleting a bucket
`DeleteBucket` refuses a bucket that holds objects or uploads, but not every backend checks and deletes in one step:

| Backend | An object written at the same time as `DeleteBucket` |
|---------|------------------------------------------------------|
| `local` | no stored object is lost: each directory is removed by a call that refuses a file and a directory that holds anything. A write or an upload at the same time can fail because its directory is gone |
| `memory` | can be lost: a write through a `Storage` that `Bucket` returned earlier succeeds between the check and the delete, and also after the delete, but the bucket no longer exists |
| `s3` | no stored object is lost: the service refuses a bucket that holds one. Uploads are checked in a separate request first, so an upload started in between does not stop the delete |
| `gcs` | no stored object is lost: the service refuses a bucket that holds one, and the staged parts of an upload are objects |
| `azure` | can be lost: the blobs are listed in one request and the container is deleted in a second one, which also deletes a blob written in between |

Before it deletes a bucket, a caller that must work on every backend stops all writers, deleters and uploads of that bucket.

## Thread Safety

The object operations of every backend are safe for concurrent use from multiple goroutines once the backend is configured. `Configure` and the setters (`SetAtRestEncrypterFactory`, `SetChangeLog` and the like) are not: call them before the backend is shared.

- `memory` guards its objects with one read-write lock. A reader keeps the content it opened when the key is overwritten or deleted.
- `local` replaces an object with an atomic rename, so a reader never sees a partial object. The object and its sidecar file are two writes: with concurrent writers of one key, the metadata can come from another write than the content.
- `s3`, `gcs` and `azure` share one SDK client and add no lock around object operations; the service orders concurrent requests for one key.
- `UpdateMetadata` on `azure` is two requests: the custom pairs first, then the content type and content encoding. Two updates of one blob at the same time can both succeed and leave the custom pairs of one with the content type of the other, and when the second request fails, the custom pairs of the first stay. A caller serializes the updates and writes of one blob, and repeats an update that failed.

A `*common.Metadata` must not be shared by concurrent calls: `local` and `memory` set its size, modification time and ETag. `memory` also keeps the value it was given, so the caller must not change it, or its `Custom` map, after the call.

## Performance Characteristics

### Local Backend
- Fastest for single-machine deployments
- Limited by disk I/O
- No network overhead

### Cloud Backends (S3, GCS, Azure)
- Network latency affects all operations
- Bandwidth-limited for large objects
- Support concurrent operations for parallelism
- May have rate limits depending on configuration

### Archive Backends
- Write-only from application perspective
- Retrieval requires restoration period
- Lowest cost per GB
- Not suitable for frequently accessed data

## Facade Pattern

The recommended way to use go-objstore is through the `objstore` facade package. The facade provides:
- Centralized API with input validation
- Multi-backend routing via `backend:key` syntax
- Security validation for all inputs
- Simple initialization

### Simplified Initialization (Recommended)

The facade can create backends internally via the factory:

```go
import "github.com/jeremyhahn/go-objstore/pkg/objstore"

err := objstore.Initialize(&objstore.FacadeConfig{
    BackendConfigs: map[string]objstore.BackendConfig{
        "default": {
            Type:     "local",
            Settings: map[string]string{"path": "/data/storage"},
        },
        "archive": {
            Type:     "s3",
            Settings: map[string]string{"bucket": "my-archive"},
        },
    },
    DefaultBackend: "default",
})
```

### Using the Facade API

After initialization, use the facade functions directly:

```go
// Store an object (uses default backend)
objstore.Put("key.txt", reader)

// Retrieve an object
data, _ := objstore.Get("key.txt")

// Use specific backend with backend:key syntax
objstore.PutWithContext(ctx, "archive:backup.tar", reader)
objstore.GetWithContext(ctx, "archive:backup.tar")
```

## Factory Pattern (Internal)

The factory is now primarily used internally by the facade. Direct factory usage is still supported for legacy code or advanced use cases:

```go
import (
    "github.com/jeremyhahn/go-objstore/pkg/factory"
    "github.com/jeremyhahn/go-objstore/pkg/objstore"
    "github.com/jeremyhahn/go-objstore/pkg/common"
)

// Create storage manually
storage, _ := factory.NewStorage("local", map[string]string{"path": "/data"}, common.Credentials{})

// Initialize facade with pre-configured storage
objstore.Initialize(&objstore.FacadeConfig{
    Backends: map[string]common.Storage{"default": storage},
    DefaultBackend: "default",
})
```

The factory handles:
- Backend selection based on type string
- Configuration parsing and validation
- Backend initialization with proper credentials
- Error handling for missing dependencies

## Consumers: the go-qrdb storage provider

SPEC row `qrdb-storage-provider` (planned). When object storage is configured as a go-qrdb backend storage provider, go-qrdb's storage API uses the go-objstore `Storage` interface and its `local`, `s3`, `gcs` and `azure` backends. `glacier` and `azurearchive` (the SPEC row writes `azure-archive`) serve as archive destinations only, through `Archiver`, never as `Storage`.

- go-qrdb is the provider seam and consumes go-objstore. go-objstore takes no go-qrdb dependency and keeps go-enclave its only first-party dependency.
- go-quicbaas chooses which go-objstore backend each configuration uses.
- go-objstore keeps the interface above and the backend configuration it already documents: [backends](../backends/README.md) and [storage backend configuration](../configuration/storage-backends.md).

A consumer may rely on the following, for every backend:
- **Typed errors**: the sentinels under [Error Handling](#error-handling), matched with `errors.Is`, for the backends the table names.
- **Context cancellation**: `PutWithContext`, `GetWithContext`, `DeleteWithContext`, `UpdateMetadata`, `Exists`, `ListWithContext` and `ListWithOptions` fail when the context is already cancelled or past its deadline; the error differs per backend (see [Context Support](#context-support)). Cancellation is not a rollback: a write already in flight may still publish, so a caller must not assume that a cancelled write left nothing behind.
- **Concurrent use**: the object operations of a configured backend are safe for use from multiple goroutines (see [Thread Safety](#thread-safety)).
- **Readers it must close**: `Get` and `GetWithContext` return an `io.ReadCloser`; the consumer closes it to release the connection or file handle.

The contract suite in `internal/storagetest` runs on `local` and `memory` only. It does not run on `s3`, `gcs` or `azure`, so these guarantees are not verified by it there. It asserts only what all five backends do; the differences listed under [Metadata](#metadata), [Context Support](#context-support) and [Error Handling](#error-handling) are left to the tests of each backend.
