# Storage Layer Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-10-09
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

The atomic create `PutIfAbsent`, which stores an object only when its key is free, is not part of `Storage` but the optional interface `common.ConditionalPutter`, found by a type assertion. The `local`, `memory` and `s3` backends have it, and so does the encrypting wrapper over them; for any other backend the facade returns `common.ErrNotSupported`. `s3` refuses the call with the same error when a custom `endpoint` is set and [`endpointConditionalPut`](../configuration/storage-backends.md#conditional-puts-on-a-custom-endpoint) is not `"true"`.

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
