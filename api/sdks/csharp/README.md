# Go-ObjStore C# SDK

> **Status: NORMATIVE** · Scope: go-objstore C# SDK · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

C# client for a [go-objstore](https://github.com/jeremyhahn/go-objstore) server over REST, gRPC, QUIC/HTTP3, MCP and a Unix socket. It targets .NET 9.

## Transports

| Protocol | Class | Default address | Credentials sent | Streaming |
|----------|-------|-----------------|------------------|-----------|
| REST | `RestClient` | `http://localhost:8080` | `Authorization: Bearer`, `X-Tenant-ID`, custom headers | Yes |
| gRPC | `GrpcClient` | `http://localhost:50051` | Same, as call metadata | Buffered in memory |
| QUIC/HTTP3 | `QuicClient` | `https://localhost:4433` | Same as REST | Yes |
| MCP | `McpClient` | `http://localhost:8081` | Same as REST | Buffered, limited by `MaxBufferSize` |
| Unix socket | `UnixClient` | `/var/run/objstore.sock` | None; the server reads the peer credential | Buffered, limited by `MaxBufferSize` |

The server turns REST and gRPC on by default. QUIC, MCP and the Unix socket are off until configured. `QuicClient` needs HTTP/3 support in the .NET runtime (`libmsquic` on Linux). `MaxBufferSize` defaults to 64 MiB.

## Installation

The SDK is not on NuGet. Build it from a clone and reference the project:

```bash
git clone https://github.com/jeremyhahn/go-objstore.git
dotnet add MyApp.csproj reference go-objstore/api/sdks/csharp/ObjStore.SDK.csproj
```

## Quick Start

### Using REST Client

```csharp
using ObjStore.SDK;
using ObjStore.SDK.Models;
using System.Text;

// Create a REST client
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Put an object
var data = Encoding.UTF8.GetBytes("Hello, World!");
var metadata = new ObjectMetadata
{
    ContentType = "text/plain",
    Custom = new Dictionary<string, string>
    {
        ["author"] = "John Doe",
        ["department"] = "Engineering"
    }
};

var etag = await client.PutAsync("documents/hello.txt", data, metadata);
Console.WriteLine($"Object stored with ETag: {etag}");

// Get an object
var (retrievedData, retrievedMetadata) = await client.GetAsync("documents/hello.txt");
var content = Encoding.UTF8.GetString(retrievedData);
Console.WriteLine($"Retrieved: {content}");

// List objects
var listResponse = await client.ListAsync(prefix: "documents/");
foreach (var obj in listResponse.Objects)
{
    Console.WriteLine($"Found: {obj.Key} ({obj.Metadata?.Size} bytes)");
}

// Delete an object
await client.DeleteAsync("documents/hello.txt");
```

### Using gRPC Client

```csharp
using var client = ObjectStoreClientFactory.CreateGrpcClient("http://localhost:50051");

// Same API as REST client
var etag = await client.PutAsync("test/file.txt", data);
var (retrievedData, metadata) = await client.GetAsync("test/file.txt");
```

### Using QUIC/HTTP3 Client

```csharp
using var client = ObjectStoreClientFactory.CreateQuicClient("https://localhost:4433");

// Same API as REST and gRPC clients
var etag = await client.PutAsync("test/file.txt", data);
```

### Using MCP Client

MCP (Model Context Protocol) transports object store operations as JSON-RPC 2.0 tool calls over HTTP POST.

```csharp
using var client = ObjectStoreClientFactory.CreateMcpClient("http://localhost:8081");

// Same API as all other clients
var etag = await client.PutAsync("test/file.txt", data);
var (bytes, _) = await client.GetAsync("test/file.txt");
```

### Using Unix Domain Socket Client

The Unix client communicates over a local socket using newline-delimited JSON-RPC 2.0.
Authentication is peer-credential based on the server side; no token is required.

```csharp
using var client = ObjectStoreClientFactory.CreateUnixClient("/var/run/objstore.sock");

var etag = await client.PutAsync("local/file.bin", data);
var health = await client.HealthAsync();
```

### App-Layer Authentication

The REST, QUIC, MCP and gRPC clients accept an optional token, tenant and headers. The server binaries
do not read bearer tokens: they authenticate a client certificate, or the peer credential on the Unix
socket. A token is useful behind a proxy, or with a server that embeds its own authenticator. For a
client certificate, pass your own `HttpClient` or `GrpcChannel` to the constructor.

```csharp
// Bearer token
using var tokenClient = new RestClient(
    "http://localhost:8080",
    token: "my-bearer-token");

// Bearer token + tenant ID + custom headers
using var tenantClient = new RestClient(
    "http://localhost:8080",
    token: "my-bearer-token",
    tenantId: "acme-corp",
    headers: new Dictionary<string, string> { ["X-App-Version"] = "2.0" });

// gRPC with token, tenant and TLS options
using var grpcClient = new GrpcClient(
    "https://localhost:50051",
    allowInsecureTls: false,
    caCertPath: "/etc/ssl/certs/my-ca.pem",
    token: "my-bearer-token",
    tenantId: "acme-corp");
```

### Streaming

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Upload without holding the whole file in memory
await using var fileStream = File.OpenRead("/large/file.bin");
await client.PutStreamAsync("backups/file.bin", fileStream);

// Read the response as it arrives
var (stream, metadata) = await client.GetStreamAsync("backups/file.bin");
await using var output = File.Create("/local/file.bin");
await stream.CopyToAsync(output);
```

## Advanced Usage

### Lifecycle Policies

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Add a lifecycle policy
var policy = new LifecyclePolicy
{
    Id = "delete-old-logs",
    Prefix = "logs/",
    RetentionSeconds = 86400 * 30, // 30 days
    Action = "delete"
};

await client.AddPolicyAsync(policy);

// Get all policies
var policies = await client.GetPoliciesAsync();

// Apply policies
var (success, policiesCount, objectsProcessed) = await client.ApplyPoliciesAsync();
Console.WriteLine($"Applied {policiesCount} policies to {objectsProcessed} objects");

// Remove a policy
await client.RemovePolicyAsync("delete-old-logs");
```

`GetPoliciesAsync` sets `ProviderOnly` on a policy that does not state its rule
in full, such as one with a tag or size filter. Only the storage provider can
apply it, and `AddPolicyAsync` refuses it with a `ValidationException`.

`KeepNewest` is a number of backup sets, not of objects. A `delete` policy with it
keeps that many of the newest complete sets below its prefix at any age:

```csharp
await client.AddPolicyAsync(new LifecyclePolicy
{
    Id = "expire-backups",
    Prefix = "backups/db/", // empty or ending in "/"
    RetentionSeconds = 86400 * 5,
    Action = "delete",
    KeepNewest = 1
});
```

The code that uploads the backups writes each set and its `_COMPLETE` marker as [Keep the newest backup sets](../../../docs/lifecycle/README.md#keep-the-newest-backup-sets) says.
A listed policy without the count has 0, and `AddPolicyAsync` refuses a negative
count with a `ValidationException`.

### Replication Policies

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Add a replication policy
var replicationPolicy = new ReplicationPolicy
{
    Id = "replicate-to-backup",
    SourceBackend = "s3",
    SourceSettings = new Dictionary<string, string>
    {
        ["bucket"] = "primary-bucket",
        ["region"] = "us-east-1"
    },
    DestinationBackend = "gcs",
    DestinationSettings = new Dictionary<string, string>
    {
        ["bucket"] = "backup-bucket"
    },
    CheckIntervalSeconds = 300,
    Enabled = true,
    ReplicationMode = ReplicationMode.Transparent
};

await client.AddReplicationPolicyAsync(replicationPolicy);

// Trigger replication
await client.TriggerReplicationAsync(policyId: "replicate-to-backup");

// Get replication status
var status = await client.GetReplicationStatusAsync("replicate-to-backup");
Console.WriteLine($"Synced: {status.TotalObjectsSynced}, Errors: {status.TotalErrors}");
```

The server binaries do not run replication on `CheckIntervalSeconds`, or lifecycle policies on a schedule. Call `TriggerReplicationAsync` and `ApplyPoliciesAsync`.

### Archive Objects

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Archive an object to a different backend
await client.ArchiveAsync(
    key: "important/document.pdf",
    destinationType: "glacier",
    destinationSettings: new Dictionary<string, string>
    {
        ["vaultName"] = "archive-vault",
        ["region"] = "us-west-2"
    }
);
```

### Metadata Operations

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Get metadata without downloading content
var metadata = await client.GetMetadataAsync("documents/large-file.bin");
Console.WriteLine($"Size: {metadata.Size} bytes");
Console.WriteLine($"Last Modified: {metadata.LastModified}");

// Update metadata
var updatedMetadata = new ObjectMetadata
{
    ContentType = "application/json",
    Custom = new Dictionary<string, string>
    {
        ["version"] = "2.0",
        ["updated"] = DateTime.UtcNow.ToString("o")
    }
};
await client.UpdateMetadataAsync("documents/config.json", updatedMetadata);
```

### Health Checks

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

var health = await client.HealthAsync();
if (health.Status == HealthStatus.Serving)
{
    Console.WriteLine("Service is healthy");
}
```

Over the Unix socket the server answers `ok`, which the client reports as `HealthStatus.Unknown`.

## Error Handling

All SDK errors derive from `ObjectStoreException`, which exposes a nullable `StatusCode`
(the HTTP status code or its equivalent for non-HTTP transports):

```text
ObjectStoreException                  base type, optional StatusCode
├── ValidationException               invalid request (400, gRPC InvalidArgument, JSON-RPC -32602)
├── AuthenticationException           missing/invalid credentials (401, gRPC Unauthenticated, JSON-RPC -32002)
├── AuthorizationException            permission denied (403, gRPC PermissionDenied, JSON-RPC -32001)
├── ObjectNotFoundException           object missing (404, gRPC NotFound, JSON-RPC -32004); carries Key
├── PolicyNotFoundException           lifecycle/replication policy missing (404, REST only); carries PolicyId, PolicyType
├── AlreadyExistsException            resource already exists (409, gRPC AlreadyExists, JSON-RPC -32005)
├── RateLimitException                rate limited (429, gRPC ResourceExhausted, JSON-RPC -32029)
├── ConnectionException               transport-level connection failure; carries Endpoint
└── OperationFailedException          any other failure (5xx etc.); carries Operation and StatusCode
```

Errors are classified by status or error code, never by message text:

| Exception | HTTP (REST/QUIC/MCP) | gRPC | JSON-RPC (MCP/Unix) |
|-----------|----------------------|------|---------------------|
| `ValidationException` | 400 | `InvalidArgument` | -32602 |
| `AuthenticationException` | 401 | `Unauthenticated` | -32002 |
| `AuthorizationException` | 403 | `PermissionDenied` | -32001 |
| `ObjectNotFoundException` | 404 | `NotFound` | -32004 |
| `AlreadyExistsException` | 409 | `AlreadyExists` | -32005 |
| `RateLimitException` | 429 | `ResourceExhausted` | -32029 |
| `OperationFailedException` | 5xx / other | other codes | other codes |

```csharp
using ObjStore.SDK.Exceptions;

try
{
    var (data, _) = await client.GetAsync("documents/report.pdf");
}
catch (ObjectNotFoundException ex)
{
    Console.WriteLine($"Missing object: {ex.Key}");
}
catch (AuthenticationException)
{
    // Refresh the bearer token and retry
}
catch (RateLimitException)
{
    // Back off and retry later
}
catch (ObjectStoreException ex)
{
    Console.WriteLine($"Operation failed (HTTP {ex.StatusCode}): {ex.Message}");
}
```

## Building from Source

### Prerequisites

- .NET 9 SDK
- Docker (for integration tests)
- Make (optional, for using Makefile)

### Build Commands

| Target | Runs |
|--------|------|
| `make build` | Restore and build |
| `make test` | Unit tests in Docker |
| `make integration-test` | Integration tests in Docker against a server container |
| `make coverage` | Unit tests on the host with a coverage report |
| `make package` | A NuGet package in `dist/` |
| `make format`, `make lint` | Format and lint |
| `make clean` | Removes build output |

## API Reference

### IObjectStoreClient Interface

All client implementations (`RestClient`, `GrpcClient`, `QuicClient`, `McpClient`, `UnixClient`) implement the `IObjectStoreClient` interface:

#### Object Operations

- `Task<string?> PutAsync(string key, byte[] data, ObjectMetadata? metadata = null, CancellationToken cancellationToken = default)`
- `Task<string?> PutWithMetadataAsync(string key, byte[] data, ObjectMetadata metadata, CancellationToken cancellationToken = default)`
- `Task<string?> PutStreamAsync(string key, Stream data, ObjectMetadata? metadata = null, CancellationToken cancellationToken = default)`
- `Task<(byte[] Data, ObjectMetadata? Metadata)> GetAsync(string key, CancellationToken cancellationToken = default)`
- `Task<(Stream Data, ObjectMetadata? Metadata)> GetStreamAsync(string key, CancellationToken cancellationToken = default)`
- `Task<bool> DeleteAsync(string key, CancellationToken cancellationToken = default)`
- `Task<ListObjectsResponse> ListAsync(string? prefix = null, string? delimiter = null, int? maxResults = null, string? continueFrom = null, CancellationToken cancellationToken = default)`
- `Task<bool> ExistsAsync(string key, CancellationToken cancellationToken = default)`

#### Metadata Operations

- `Task<ObjectMetadata?> GetMetadataAsync(string key, CancellationToken cancellationToken = default)`
- `Task<bool> UpdateMetadataAsync(string key, ObjectMetadata metadata, CancellationToken cancellationToken = default)`

#### Lifecycle Operations

- `Task<bool> AddPolicyAsync(LifecyclePolicy policy, CancellationToken cancellationToken = default)`
- `Task<bool> RemovePolicyAsync(string id, CancellationToken cancellationToken = default)`
- `Task<List<LifecyclePolicy>> GetPoliciesAsync(string? prefix = null, CancellationToken cancellationToken = default)`
- `Task<(bool Success, int PoliciesCount, int ObjectsProcessed)> ApplyPoliciesAsync(CancellationToken cancellationToken = default)`

#### Replication Operations

- `Task<bool> AddReplicationPolicyAsync(ReplicationPolicy policy, CancellationToken cancellationToken = default)`
- `Task<bool> RemoveReplicationPolicyAsync(string id, CancellationToken cancellationToken = default)`
- `Task<List<ReplicationPolicy>> GetReplicationPoliciesAsync(CancellationToken cancellationToken = default)`
- `Task<ReplicationPolicy?> GetReplicationPolicyAsync(string id, CancellationToken cancellationToken = default)`
- `Task<TriggerReplicationResult> TriggerReplicationAsync(string? policyId = null, bool parallel = false, int workerCount = 4, CancellationToken cancellationToken = default)`
- `Task<ReplicationStatus?> GetReplicationStatusAsync(string id, CancellationToken cancellationToken = default)`

#### Other Operations

- `Task<HealthResponse> HealthAsync(string? service = null, CancellationToken cancellationToken = default)`
- `Task<bool> ArchiveAsync(string key, string destinationType, Dictionary<string, string>? destinationSettings = null, CancellationToken cancellationToken = default)`

## License

AGPL-3.0 or commercial. See [LICENSE](../../../LICENSE) and [LICENSE-COMMERCIAL.md](../../../LICENSE-COMMERCIAL.md).
