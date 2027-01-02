# Go-ObjStore C# SDK

> **Status: NORMATIVE** · Scope: go-objstore C# SDK · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

C# client for a [go-objstore](https://github.com/jeremyhahn/go-objstore) server over REST, gRPC, QUIC/HTTP3, MCP and a Unix socket. It targets .NET 9.

## Transports

| Protocol | Class | Default address | Credentials sent | Streaming |
|----------|-------|-----------------|------------------|-----------|
| REST | `RestClient` | `http://localhost:8080` | `Authorization: Bearer`, `X-Tenant-ID`, custom headers | Yes |
| gRPC | `GrpcClient` | `http://localhost:50051` | Same, as call metadata | Buffered in memory |
| QUIC/HTTP3 | `QuicClient` | `https://localhost:4433` | Same as REST | Yes |
| MCP | `McpClient` | `http://localhost:8081` | Same as REST | Buffered; `MaxBufferSize` limits `PutStreamAsync` |
| Unix socket | `UnixClient` | `/var/run/objstore.sock` | None; the server reads the peer credential | Buffered; `MaxBufferSize` limits `PutStreamAsync` |

The server turns REST and gRPC on by default. QUIC, MCP and the Unix socket are off until configured. `QuicClient` needs HTTP/3 support in the .NET runtime (`libmsquic` on Linux). `MaxBufferSize` defaults to 64 MiB; a longer stream throws `OperationFailedException`. `PutAsync` does not check it.

`GetStreamAsync` over gRPC, MCP and the Unix socket reads the whole object into memory before it returns. MCP does not return the metadata of an object with its data: `GetAsync` returns `null` as metadata. Use `GetMetadataAsync`, which leaves `LastModified` empty over MCP.

`PutAsync` and `PutStreamAsync` return the ETag over REST. Over gRPC they return it only for an upload with metadata to a `local` or `memory` backend, and an empty string otherwise. Over MCP they return the key, and over QUIC and the Unix socket `null`.

### Size limits

The server binaries limit the size of one request. A deployment can change two of the limits: `grpc.max_recv_msg_size` for gRPC and `quic.max_body_size` for QUIC. The table gives their defaults; ask the operator of the server for the values it runs with. The REST, MCP and Unix socket limits have no setting.

| Transport | Largest request | Largest object to upload |
|-----------|-----------------|--------------------------|
| REST | 100 MiB body | 100 MiB |
| QUIC | `quic.max_body_size`, 100 MiB by default | The same as the limit |
| gRPC | `grpc.max_recv_msg_size`, 32 MiB by default | Just under the limit |
| MCP | 100 MiB body | About 75 MiB; the data is base64 in JSON |
| Unix socket | 10 MiB line | About 7.5 MiB; the data is base64 in JSON |

The Unix socket limit is below the default of `MaxBufferSize`. The server closes the connection on a longer request, and the client throws `OperationFailedException`.

Over QUIC, the server refuses a larger object only when the request has its length. `PutStreamAsync` with a stream that cannot seek sends no length: the server stores the object cut off at `quic.max_body_size`, and the call still succeeds.

The server also limits the time: over REST and MCP it closes the connection when an upload or a download takes more than 60 seconds.

## Installation

The SDK is not on NuGet. Build it from a clone and reference the project:

```bash
git clone https://github.com/jeremyhahn/go-objstore.git
dotnet add MyApp.csproj reference go-objstore/api/sdks/csharp/ObjStore.SDK.csproj
```

## Quick Start

### Start a server

From a clone of this repository:

```bash
make build-server
./bin/objstore-server -path ./data
```

REST listens on port 8080 and gRPC on port 50051, both on loopback. Add `-mcp` for MCP on port 8081, `-unix -unix-socket /tmp/objstore.sock` for the Unix socket, or `-quic -quic-self-signed` for QUIC on UDP port 4433 with a self-signed certificate.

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
client certificate, pass your own `HttpClient` or `GrpcChannel` to the constructor. The same holds for a server with a
self-signed certificate.

These constructors take no token, tenant or headers. Set the `BaseAddress` of your `HttpClient`, and add
the headers to its `DefaultRequestHeaders`. The SDK does not dispose an `HttpClient` you pass, but
`GrpcClient` disposes the channel you pass.

```csharp
using ObjStore.SDK.Clients;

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

### Dependency Injection

`ObjStore.SDK.Extensions` registers one client as `IObjectStoreClient`. Each method takes an `Action<ObjectStoreClientOptions>` or an `IConfiguration` section:

```csharp
using ObjStore.SDK.Extensions;

services.AddObjectStoreRestClient(options =>
{
    options.BaseUrl = "http://localhost:8080";
    options.Timeout = TimeSpan.FromSeconds(30);
});
```

| Method | Options it uses |
|--------|-----------------|
| `AddObjectStoreRestClient`, `AddObjectStoreQuicClient` | `BaseUrl`, `Timeout` |
| `AddObjectStoreGrpcClient` | `BaseUrl`, `MaxMessageSize` |
| `AddObjectStoreMcpClient` | `BaseUrl`, `Timeout`, `Token`, `TenantId`, `Headers`, `MaxBufferSize` |
| `AddObjectStoreUnixClient` | `BaseUrl` (the socket path), `MaxBufferSize` |

`Timeout` and `MaxMessageSize` have no default in the SDK: the defaults of `HttpClient` (100 seconds) and of the gRPC channel apply. `AddObjectStoreMcpClient` does not work in this version: two constructors of `McpClient` match, so the container throws `InvalidOperationException` when it creates the client. Register an `McpClient` that you create yourself. REST, QUIC and gRPC clients registered this way send no `Token`, `TenantId` or `Headers`. The other options (`Protocol`, `RetryCount`, `RetryDelay`, `UseExponentialBackoff`, `AllowInsecureTls`, `CaCertificatePath`) have no effect. The SDK does not retry a failed request.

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

if (!await client.AddPolicyAsync(policy))
{
    Console.WriteLine("The server refused the policy");
}

// Get all policies
var policies = await client.GetPoliciesAsync();

// Apply policies
var (success, policiesCount, objectsProcessed) = await client.ApplyPoliciesAsync();
Console.WriteLine($"Applied {policiesCount} policies to {objectsProcessed} objects");

// Remove a policy
await client.RemovePolicyAsync("delete-old-logs");
```

`Action` is `delete` or `archive`. An `archive` policy also needs `DestinationType` and `DestinationSettings`. Add it over REST, gRPC or QUIC: `McpClient` does not send the settings, and `UnixClient` sends no destination, so the server stores a policy that never archives. `GetPoliciesAsync` returns no destination on any transport, and over MCP `RetentionSeconds` holds nanoseconds.

One `ApplyPoliciesAsync` call checks only the first page of the object list, 1000 objects by default, over all prefixes. An object that the server fails to delete or archive is not in the count, and `Success` is still `true`.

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
var trigger = await client.TriggerReplicationAsync(policyId: "replicate-to-backup");
Console.WriteLine($"Success: {trigger.Success}, failed objects: {trigger.SyncResult?.Failed}");

// Get replication status, null when the server has none
var status = await client.GetReplicationStatusAsync("replicate-to-backup");
Console.WriteLine($"Synced: {status?.TotalObjectsSynced}, Errors: {status?.TotalErrors}");
```

Add a policy over REST, gRPC or QUIC. `McpClient` does not send the settings, the prefix or the mode, and `UnixClient` does not send the source backend, the source settings or the mode. `TriggerReplicationAsync` uses `parallel` and `workerCount` only over REST.

The server refuses credentials in `SourceSettings` and `DestinationSettings`. It must be built with the build tag of each backend the policy names, and it refuses a `local` backend unless `replication.allow_client_local_backends` is true.

The server binaries do not run replication on `CheckIntervalSeconds`, or lifecycle policies on a schedule. Call `TriggerReplicationAsync` and `ApplyPoliciesAsync`.

### Archive Objects

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Archive an object to a different backend
var archived = await client.ArchiveAsync(
    key: "important/document.pdf",
    destinationType: "glacier",
    destinationSettings: new Dictionary<string, string>
    {
        ["vaultName"] = "archive-vault",
        ["region"] = "us-west-2"
    }
);
```

The server must be built with the `glacier` or `azurearchive` build tag to use that type. It refuses a `local` destination unless `archive.allow_client_local_destinations` is true.

### Metadata Operations

```csharp
using var client = ObjectStoreClientFactory.CreateRestClient("http://localhost:8080");

// Get metadata without downloading content
var metadata = await client.GetMetadataAsync("documents/large-file.bin");
Console.WriteLine($"Size: {metadata?.Size} bytes");
Console.WriteLine($"Last Modified: {metadata?.LastModified}");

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

Over the Unix socket, `GetMetadataAsync`, `GetAsync` and `GetStreamAsync` return only the content type, the content encoding and the custom metadata. Over QUIC, custom metadata travels in HTTP headers, so the case of a key is not kept: the server stores `author` as `Author`.

`ListAsync` returns only the keys over MCP, which also ignores `delimiter`. Over QUIC and the Unix socket, `CommonPrefixes` is always empty.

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

The SDK's own exceptions derive from `ObjectStoreException`, which exposes a nullable `StatusCode`
(the HTTP status code or its equivalent for non-HTTP transports):

```text
ObjectStoreException                  base type, optional StatusCode
├── ValidationException               invalid request (400, gRPC InvalidArgument, JSON-RPC -32602)
├── AuthenticationException           missing/invalid credentials (401, gRPC Unauthenticated, JSON-RPC -32002)
├── AuthorizationException            permission denied (403, gRPC PermissionDenied, JSON-RPC -32001)
├── ObjectNotFoundException           object missing (404, gRPC NotFound, JSON-RPC -32004); carries Key (over MCP and Unix: the called method, not the key)
├── PolicyNotFoundException           replication policy missing (404, REST only); carries PolicyId, PolicyType
├── AlreadyExistsException            resource already exists (409, gRPC AlreadyExists, JSON-RPC -32005)
├── RateLimitException                rate limited (429, gRPC ResourceExhausted, JSON-RPC -32029)
├── ConnectionException               no connection (any MCP or Unix call, REST HealthAsync); carries Endpoint
└── OperationFailedException          any other failure (5xx etc.); carries Operation and StatusCode
```

Errors are classified by status or error code. The exception is gRPC: `GetAsync`, `DeleteAsync` and `UpdateMetadataAsync` also read "not found" in the status message as a missing object:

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

### Failures that do not throw

Check the return value. Over REST and QUIC an error status does not throw in these calls:

| Call | Result on an error status |
|------|---------------------------|
| `DeleteAsync`, `ArchiveAsync`, `AddPolicyAsync`, `RemovePolicyAsync`, `AddReplicationPolicyAsync`, `RemoveReplicationPolicyAsync` | `false` |
| `UpdateMetadataAsync` | `false`; `ObjectNotFoundException` on 404 |
| `GetMetadataAsync`, `GetReplicationStatusAsync` | `null` |
| `GetReplicationPolicyAsync` | `null`; `PolicyNotFoundException` on 404 over REST |
| `GetPoliciesAsync`, `GetReplicationPoliciesAsync` | An empty list |
| `ApplyPoliciesAsync` | `(false, 0, 0)` |
| `TriggerReplicationAsync` | `Success` is `false` |
| `HealthAsync` | `HealthStatus.NotServing` |

Over gRPC, `DeleteAsync` also returns `false` for a missing object. Over REST, the server answers 404 to `GetAsync` for every failure to read the object, so `ObjectNotFoundException` can also mean a backend error.

So `null` from `GetMetadataAsync` can mean a missing object, but also a refused request. `ExistsAsync` returns `false` only on 404 and throws on any other error.

### Exceptions from the libraries below

Some calls do not wrap the error of the transport library. Catch these too:

- gRPC: `Grpc.Core.RpcException` from every call except `PutAsync`, `PutStreamAsync` and `DeleteAsync`. `GetAsync`, `GetStreamAsync` and `UpdateMetadataAsync` wrap only the codes in the table above.
- QUIC: `HttpRequestException` when the connection fails, from every call except `PutAsync` and `PutStreamAsync`. REST wraps it in `OperationFailedException`.
- REST, QUIC and MCP: `TaskCanceledException` on a timeout.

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
| `make coverage` | All tests on the host with a coverage report; the integration tests need a running server |
| `make package` | A NuGet package in `dist/` |
| `make format`, `make lint` | Format and lint |
| `make clean` | Removes build output, but not `dist/`, and the Docker containers and volumes of the tests |

## API Reference

### IObjectStoreClient Interface

All client implementations (`RestClient`, `GrpcClient`, `QuicClient`, `McpClient`, `UnixClient`) implement the `IObjectStoreClient` interface:

#### Object Operations

**Check every key before you pass it to an object call.** The rules are in [Check keys](../README.md#check-keys).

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
