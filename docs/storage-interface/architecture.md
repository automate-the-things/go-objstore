# Storage Layer Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

The storage layer provides a unified interface for object storage operations across different backends. This document describes the interface design, backend implementations, and key concepts.

## Storage Interface

The `Storage` interface embeds `LifecycleManager` and has 18 methods, three of them from `LifecycleManager`:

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
- `Archive` - Copy an object to an archive backend; the source object stays

Every storage backend implements the whole interface. They differ in these ways:

- `gcs` and `azure` ignore the metadata passed to `PutWithMetadata`. Set it
  with `UpdateMetadata`.
- `UpdateMetadata` replaces the content type, content encoding and custom
  metadata. A field you leave empty is cleared.
- `GetMetadata` on `gcs` returns no ETag and no last-modified time. When the
  request fails for a reason other than a missing object, it returns empty
  metadata and no error.
- `ListWithOptions` on `gcs` and `azure` returns keys without metadata. On
  `azure` it also ignores `Delimiter` and reads every matching key before it
  returns a page.
- `Put`, `PutWithContext` and `PutWithMetadata` on `s3` need a reader that also
  implements `io.Seeker`, such as `*bytes.Reader` or `*os.File`. For any
  other reader the request carries the checksum of an empty body, and Amazon S3
  refuses it.
- `AddPolicy` on `gcs` does not store the policy ID. `GetPolicies` returns IDs
  of the form `rule-<index>`; pass one of those to `RemovePolicy`.
- Lifecycle policies on `azure` need the `subscriptionID` and `resourceGroup`
  settings. Without them `AddPolicy` and `RemovePolicy` return
  `ErrLifecycleNotAvailable`, and `GetPolicies` returns an empty list.
  `GetPolicies` also returns an empty list when the request to Azure fails.
- An archive policy on `s3`, `gcs` or `azure` becomes a lifecycle rule of the
  cloud service that moves objects to its archive storage class or tier. It
  ignores the policy's `Destination`.

Capabilities that not every backend has are separate interfaces found by type assertion: `BucketManager`, `MultipartUploader`, `ReplicationCapable` and `PathAccessor`.

## Data Flow

**Write.** The facade validates the key and metadata and picks the backend from a `backend:key` reference. An encrypting wrapper, if the backend has one, encrypts the stream. The backend stores the object and its metadata. Lifecycle policies are not evaluated on write.

**Read.** The backend returns a reader; an encrypting wrapper returns the decrypted stream. The caller closes the reader.

**List.** `ListWithOptions` returns one page and a `NextToken`. Pass the token back in `ContinueFrom` to read the next page; an empty token means there is none. `MaxResults` limits the page; 0 means the backend default of 1000.

## Backend Implementations

Names in parentheses are the backend types passed to the factory.

### Local Filesystem (`local`)
Stores objects as files in a directory tree. Metadata is kept in a sidecar file
beside each object, with the suffix `.metadata.json`.

### Memory (`memory`)
Holds objects in process memory. They are lost when the process ends.

### Amazon S3 (`s3`)
Uses the AWS SDK for Go v1. The `endpoint` and `forcePathStyle` settings reach
S3-compatible services.

### Google Cloud Storage (`gcs`)
Uses the `cloud.google.com/go/storage` client, which authenticates with
application default credentials.

### Azure Blob Storage (`azure`)
Uses the `azure-storage-blob-go` client with an account name and key. Lifecycle
policies go through the Azure management API.

### Archive Backends (`glacier`, `azurearchive`)
These are archive destinations only. They implement `Archiver`, not `Storage`:
`factory.NewStorage` returns `ErrArchiveOnlyBackend` for them, and go-objstore
has no call that reads an object back from them.

## Key Concepts

### Object Keys
All backends use string keys to identify objects. Keys can contain `/` to group objects. The cloud backends and `memory` store keys flat; `local` stores them as directories and files.

### Metadata
Each object can have associated metadata:
- Content-Type (MIME type)
- Content-Encoding, such as `gzip`; go-objstore does not compress
- Size in bytes
- Last modified timestamp
- ETag for versioning and caching
- Custom key-value pairs

### Readers and Writers
Read operations return `io.ReadCloser` interfaces. Callers must close readers to release resources. Write operations accept an `io.Reader`. `local`, `gcs` and `azure` stream it; `memory` holds the whole object; `s3` needs a reader that can seek. `Archive` on `gcs` reads the whole object into memory first.

### Context Support
The cloud backends pass the context to the SDK, so a cancellation or deadline also stops a request in progress. `local` and `memory` check the context when the operation starts; cancelling it does not stop a write that is already copying data.

### Error Handling
Reading an object, or reading or updating its metadata, returns an error that
matches `common.ErrKeyNotFound` when the object does not exist. Deleting a
missing object does so on `local` and `memory` only: `s3` reports success, and
`gcs` and `azure` return the SDK error. Other failures, such as access denied, a full disk or a
network error, are returned as the underlying operating system or SDK error.
A key that breaks the [key rules](../facade/engineering.md#validation) returns an
error that matches `common.ErrInvalidArgument`.

## Thread Safety

All backend implementations are safe for concurrent use from multiple goroutines. Internal locking protects shared state where necessary.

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
            Settings: map[string]string{"bucket": "my-archive", "region": "us-east-1"},
        },
    },
    DefaultBackend: "default",
})
```

### Using the Facade API

After initialization, use the facade functions directly:

```go
// Store an object (uses default backend)
err := objstore.Put("key.txt", reader)

// Retrieve an object; close the reader when done
data, err := objstore.Get("key.txt")

// Use specific backend with backend:key syntax
err = objstore.PutWithContext(ctx, "archive:backup.tar", file)
backup, err := objstore.GetWithContext(ctx, "archive:backup.tar")
```

## Factory

The facade creates its backends through the `factory` package. Call the factory
directly to build a backend and pass it to the facade:

```go
import (
    "github.com/jeremyhahn/go-objstore/pkg/factory"
    "github.com/jeremyhahn/go-objstore/pkg/objstore"
    "github.com/jeremyhahn/go-objstore/pkg/common"
)

// Create storage manually
storage, err := factory.NewStorage("local", map[string]string{"path": "/data"}, common.Credentials{})
if err != nil {
    return err
}

// Initialize facade with pre-configured storage
err = objstore.Initialize(&objstore.FacadeConfig{
    Backends: map[string]common.Storage{"default": storage},
    DefaultBackend: "default",
})
```

The factory selects the backend by its type string and configures it. A backend
that was not compiled in returns `factory.ErrUnknownBackend`.

## Build Tags

`local` and `memory` are always compiled in. The other backends each need a
build tag:

| Tag | Backend |
|---|---|
| `awss3` | `s3` |
| `gcpstorage` | `gcs` |
| `azureblob` | `azure` |
| `glacier` | `glacier` |
| `azurearchive` | `azurearchive` |

The Makefile sets all of them by default.

## Boundaries

- A backend package never links the server stacks. `internal/depguard` enforces it ([Audit](../audit/architecture.md)).
- Loggers, authenticators, authorizers and TLS settings are supplied through `pkg/adapters`.
- The library implements no key management.
