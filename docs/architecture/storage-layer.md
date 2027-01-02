# Storage Layer Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2027-01-02
> Conflicts with this document are defects. Fix them here first.

The storage layer provides a unified interface for object storage operations across different backends. This document describes the interface design, backend implementations, and key concepts.

## Storage Interface

The `Storage` interface embeds `LifecycleManager` and defines 19 methods organized into five categories:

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
- `Archive` - Move an object to archival storage

All backends implement the complete interface, ensuring consistent behavior across different storage systems.

## Ranged reads

A backend can offer a ranged read, `common.RangeReader`, beside `Storage`. It is an optional capability found by type assertion, and `Storage` has no method for it. `common.ReadRange(ctx, storage, key, r)` makes the assertion and returns `ErrNotSupported` for a storage without the capability. `objstore.GetRange` is the facade call.

`local`, `memory`, `s3`, `gcs` and `azure` offer it. In every answer the bytes, the size and the ETag are of one revision of the object:

- `s3` serves a range with one `GetObject` that carries a `Range` header; offset, length, size and ETag come from that same answer. When the range cannot be met, the size in the error comes from a `HeadObject`, and is the size of the revision that request finds. If the range can be met at that size, the object was replaced between the two requests and the call returns `ErrUnavailable`. A replacement that the range does not fit either gives `RangeNotSatisfiableError` with the size of the replacement. If the `HeadObject` names no size, the call returns `ErrNotSupported`. An S3 endpoint that ignores the header, answers without a 206 or with another range, or sends no ETag gives `ErrNotSupported`; its bytes are never handed on. An answer without a byte counts as one of an empty object only when its `Content-Range` names no other size.
- `gcs` takes the size and the ETag from the object's attributes and reads the bytes on the condition that the generation and metageneration are unchanged. If the object changed in between, it starts again, at most three times, and then returns an error wrapping `ErrUnavailable`. Attributes that name no generation, no metageneration or no ETag are refused with `ErrNotSupported` before the bytes are asked for. So is an answer that names another generation, metageneration, size, first byte or length than asked for. The range counts stored bytes, so a range of a gzip-encoded object is a range of its compressed bytes.
- `azure` takes the size and the ETag from the blob's properties and downloads the range with `If-Match` on that ETag. If the blob changed in between, it starts again as `gcs` does. A blob with gzip among its content encodings, and one whose properties name no ETag or no size, is refused with `ErrNotSupported` before its bytes are asked for. So is an answer that is not a 206 with the `Content-Range` asked for and the ETag of the properties; its bytes are never handed on. A `BlobAPI` of the caller that has no `NewRangeReader` method gives `ErrNotSupported`.

On the three cloud backends the body is bound to the range, also when the answer names no `Content-Length`. One that ends earlier fails with `io.ErrUnexpectedEOF`, and one that goes on after the range fails with `ErrNotSupported` in place of the end of the file. The read that returns the last byte of the range does not look further, so a caller that reads `Length` bytes and closes the body does not wait for the end of the answer, and does not learn of bytes after the range.

### The range

| `common.ByteRange` | Bytes read |
|---|---|
| `{Offset: a, Length: n}` | `n` bytes from byte `a`, counted from 0 |
| `{Offset: a}` | from byte `a` to the end |
| `{Length: n, Suffix: true}` | the last `n` bytes |
| `{}` | the whole object |

`ByteRange.Resolve` holds the rules, the same for every backend:

- An end past the size is cut to the size. A suffix longer than the object is the whole object.
- A negative `Offset` or `Length`, and a suffix with an `Offset` or without a `Length`, is `ErrInvalidArgument`. The object is not looked up.
- An `Offset` at or past the size cannot be satisfied, and neither can any range of an empty object. The error is `*RangeNotSatisfiableError`, which carries the object size and unwraps to `ErrRangeNotSatisfiable`.
- A missing key is `ErrKeyNotFound`. On `local` that includes a key below an existing object, `a/b` where `a` is an object.
- A cloud backend that is not configured is `ErrNotConfigured`, and a manager that is bound to no bucket is `ErrBucketNotSet`. A `local` backend that is not configured has no directory and is `ErrPathNotSet`. `memory` needs no configuration.
- `ErrNotSupported` can also concern one object. A caller treats it as a storage without the capability.

### The result

- `RangeResult` has the body, the `Offset` and `Length` served, the total `Size` and the `ETag`. The caller closes the body.
- The bytes, `Size` and `ETag` are of one revision, also when the object is overwritten or deleted while the body is read. The body can then fail, but it never mixes two revisions.
- Two calls are not tied together. A caller that reads an object in several ranges compares `ETag` between the results and starts over when it differs.
- `GetMetadata` and the listing of `local` take the size and the ETag from the object file, as the ranged read does, so they agree with it after overlapping puts.
- On `local` and `memory` the ETag is built from whole seconds and the size. Two writes of the same size within one second share an ETag.
- `local` with an at-rest encrypter refuses every object with `ErrNotSupported`, because each object is encrypted as one stream.

### Wrappers

A type that wraps a `Storage` follows one of these rules:

- A wrapper that does not change the bytes read, a read-only wrapper among them, has `GetRange` and forwards through `common.ReadRange`.
- A wrapper that changes the bytes has `GetRange` and returns `ErrNotSupported`, as the [encryption wrapper](encryption.md#encrypting-wrapper) does.
- A wrapper without the method hides the capability. The comment of its constructor says so, and a test covers it.

## Backend Implementations

### Local Filesystem
Stores objects as files in a directory tree. Simple, fast, and useful for development and testing. Supports all operations including metadata stored in extended attributes or sidecar files.

### Amazon S3
Integrates with AWS S3 and S3-compatible services through the `endpoint` option. Uses the AWS SDK for Go v2. Supports all S3 features including metadata, multipart uploads, and lifecycle policies.

### Google Cloud Storage
Integrates with GCS using the official Google Cloud client library. Supports GCS-specific features like storage classes and Cloud IAM integration.

### Azure Blob Storage
Integrates with Azure Blob Storage using the Azure SDK for Go. Supports blob metadata, access tiers, and Azure-specific authentication methods.

### Archive Backends
AWS Glacier and Azure Archive are append-only backends used as lifecycle policy destinations. Objects written to these backends cannot be retrieved immediately and have different cost characteristics.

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

### Readers and Writers
Read operations return `io.ReadCloser` interfaces. Callers must close readers to release resources. Write operations accept `io.Reader` interfaces, allowing streaming of large objects without loading them fully into memory.

### Context Support
All context-aware operations honor context cancellation and deadlines. This allows proper timeout handling and request cancellation across network boundaries.

### Error Handling
Backends return typed errors for common conditions:
- Object not found
- Access denied
- Storage full
- Network errors
- Backend-specific errors

## Thread Safety

All backend implementations are safe for concurrent use from multiple goroutines. Internal locking protects shared state where necessary.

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

## Build Tags

Backends are conditionally compiled using build tags:
- `local` - Local filesystem backend
- `awss3` - Amazon S3 backend
- `gcs` - Google Cloud Storage backend
- `azureblob` - Azure Blob Storage backend

This reduces binary size when only specific backends are needed and reduces attack surface.
