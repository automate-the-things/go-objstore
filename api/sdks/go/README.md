# Go Client SDK for go-objstore

> **Status: NORMATIVE** · Scope: go-objstore Go SDK · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

[![Go Report Card](https://goreportcard.com/badge/github.com/jeremyhahn/go-objstore)](https://goreportcard.com/report/github.com/jeremyhahn/go-objstore)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](https://www.gnu.org/licenses/agpl-3.0)

Go client for a go-objstore server over REST, gRPC, QUIC/HTTP3, MCP and a Unix socket. Requires Go 1.27.4 or later.

## Installation

```bash
go get github.com/jeremyhahn/go-objstore/api/sdks/go
```

## Quick Start

### Start a server

From a clone of this repository:

```bash
make build-server
./bin/objstore-server -path ./data
```

REST listens on port 8080 and gRPC on port 50051, both on loopback. Add `-mcp` for MCP on port 8081, `-unix -unix-socket /tmp/objstore.sock` for the Unix socket, or `-quic -quic-self-signed` for QUIC on UDP port 4433 with a self-signed certificate.

### gRPC Client

```go
package main

import (
    "context"
    "fmt"
    "log"

    objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
)

func main() {
    // Create gRPC client
    config := &objstore.ClientConfig{
        Protocol: objstore.ProtocolGRPC,
        Address:  "localhost:50051",
    }

    client, err := objstore.NewClient(config)
    if err != nil {
        log.Fatalf("Failed to create client: %v", err)
    }
    defer client.Close()

    ctx := context.Background()

    // Put an object
    data := []byte("Hello, World!")
    metadata := &objstore.Metadata{
        ContentType: "text/plain",
        Custom: map[string]string{
            "author": "john.doe",
        },
    }

    result, err := client.Put(ctx, "my-object", data, metadata)
    if err != nil {
        log.Fatalf("Failed to put object: %v", err)
    }
    fmt.Printf("Object stored with ETag: %s\n", result.ETag)

    // Get the object
    getResult, err := client.Get(ctx, "my-object")
    if err != nil {
        log.Fatalf("Failed to get object: %v", err)
    }
    fmt.Printf("Retrieved data: %s\n", string(getResult.Data))
}
```

### REST Client

```go
config := &objstore.ClientConfig{
    Protocol:       objstore.ProtocolREST,
    Address:        "localhost:8080",
    RequestTimeout: 30 * time.Second,
}

client, err := objstore.NewClient(config)
if err != nil {
    log.Fatalf("Failed to create client: %v", err)
}
defer client.Close()

// Use the same API as gRPC client
result, err := client.Put(ctx, "my-object", data, metadata)
```

### QUIC/HTTP3 Client

```go
config := &objstore.ClientConfig{
    Protocol:           objstore.ProtocolQUIC,
    Address:            "localhost:4433",
    UseTLS:             true,
    InsecureSkipVerify: true, // For testing only!
    ConnectionTimeout:  10 * time.Second,
    RequestTimeout:     30 * time.Second,
}

client, err := objstore.NewClient(config)
if err != nil {
    log.Fatalf("Failed to create client: %v", err)
}
defer client.Close()
```

### MCP Client (JSON-RPC 2.0 over HTTP)

The MCP client speaks the Model Context Protocol transport: HTTP POST to `/`
with `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"objstore_<op>","arguments":{...}}}`.

```go
config := &objstore.ClientConfig{
    Protocol:       objstore.ProtocolMCP,
    Address:        "localhost:8081",
    RequestTimeout: 30 * time.Second,
    // Optional auth fields (see App-layer Auth section):
    Token:    "my-bearer-token",
    TenantID: "tenant-acme",
}

client, err := objstore.NewClient(config)
if err != nil {
    log.Fatalf("Failed to create MCP client: %v", err)
}
defer client.Close()
```

### Unix Socket Client

The Unix client sends newline-delimited JSON-RPC 2.0 messages over a Unix
domain socket.  `Address` is the filesystem path to the socket file.
Authentication is handled server-side via OS peercred; the client dials without
any credential.

`NewClient` connects at once and fails if the socket does not answer. The server
closes a connection that is idle for 30 seconds. The first call after that
returns an error, and the call after it reconnects.

```go
config := &objstore.ClientConfig{
    Protocol:          objstore.ProtocolUnix,
    Address:           "/var/run/objstore.sock",
    ConnectionTimeout: 5 * time.Second,
    RequestTimeout:    30 * time.Second,
}

client, err := objstore.NewClient(config)
if err != nil {
    log.Fatalf("Failed to create Unix client: %v", err)
}
defer client.Close()
```

## TLS Configuration

### With Certificate Files

```go
config := &objstore.ClientConfig{
    Protocol: objstore.ProtocolGRPC,
    Address:  "secure-server.example.com:50051",
    UseTLS:   true,
    CAFile:   "/path/to/ca.pem",
    CertFile: "/path/to/client-cert.pem",
    KeyFile:  "/path/to/client-key.pem",
}

client, err := objstore.NewClient(config)
```

### Skip Verification (Testing Only)

```go
config := &objstore.ClientConfig{
    Protocol:           objstore.ProtocolGRPC,
    Address:            "localhost:50051",
    UseTLS:             true,
    InsecureSkipVerify: true, // Never in production
}
```

## Examples

### Check Keys First

Over QUIC the server cleans the key of an object operation before it uses it, and does not report the change: `client.Delete(ctx, "a/../b")` deletes `b`. The client sends the key as you give it. A colon changes the object as well, on every transport: a server that runs with its default backend reads `default:report` as the key `report` on the backend `default`. When a key comes from user input or another system, refuse it before the call if one of these is true:

- It has a character other than `a`-`z`, `A`-`Z`, `0`-`9`, `-`, `_`, `.` and `/`. The server allows only these in a key.
- One of its components, split at `/`, is `..`, as in `a/../b`.
- A component is `.`, as in `a/./b`.
- A component is empty, as in `a//b`, `/a` and `a/b/`.

This applies to every call that takes an object key, on the client and in `PutStream` and `GetStream`:

```go
// keyCharacters matches a key that has only characters the server allows.
var keyCharacters = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

// checkKey refuses a key that the server could read as another key.
func checkKey(key string) error {
    if !keyCharacters.MatchString(key) {
        return fmt.Errorf("key %q is empty or has a character that is not allowed", key)
    }
    for _, component := range strings.Split(key, "/") {
        if component == "" || component == "." || component == ".." {
            return fmt.Errorf("key %q has the path component %q", key, component)
        }
    }
    return nil
}
```

`ErrInvalidKey` does not cover these keys: the client returns it only for an empty or blank key. The rules of the server are in [Streaming and validation](../../../docs/servers/api.md#streaming-and-validation).

### List Objects

```go
opts := &objstore.ListOptions{
    Prefix:     "documents/",
    Delimiter:  "/",
    MaxResults: 100,
}

result, err := client.List(ctx, opts)
if err != nil {
    log.Fatalf("Failed to list objects: %v", err)
}

for _, obj := range result.Objects {
    if obj.Metadata != nil { // nil over MCP
        fmt.Printf("Key: %s, Size: %d bytes\n", obj.Key, obj.Metadata.Size)
    }
}

// Handle pagination
if result.Truncated {
    opts.ContinueFrom = result.NextToken
    // Continue listing...
}
```

The MCP client ignores `Delimiter` and returns keys only, without `Metadata`. The MCP and Unix clients return no `CommonPrefixes`.

### Check Object Existence

```go
exists, err := client.Exists(ctx, "my-object")
if err != nil {
    log.Fatalf("Failed to check existence: %v", err)
}

if exists {
    fmt.Println("Object exists!")
}
```

### Metadata Operations

```go
// Get metadata only (without downloading object)
metadata, err := client.GetMetadata(ctx, "my-object")
if err != nil {
    log.Fatalf("Failed to get metadata: %v", err)
}
fmt.Printf("Size: %d, ETag: %s\n", metadata.Size, metadata.ETag)

// Update metadata
newMetadata := &objstore.Metadata{
    ContentType: "application/json",
    Custom: map[string]string{
        "version": "2.0",
    },
}

err = client.UpdateMetadata(ctx, "my-object", newMetadata)
if err != nil {
    log.Fatalf("Failed to update metadata: %v", err)
}
```

The metadata fields that a client fills in depend on the protocol:

- gRPC never sets `LastModified`.
- REST does not set `ContentEncoding` in `GetMetadata`.
- MCP sets only `Size` in `Get`.
- Unix sets only `ContentType`, `ContentEncoding` and `Custom` in `Get` and `GetMetadata`.
- MCP and Unix return no `ETag` from `Put`.
- `GetStream` over REST does not set `Custom`.

Over REST and QUIC, `Get` and `GetStream` decompress an object whose `ContentEncoding` is `gzip`. The returned metadata then has no `ContentEncoding`, and `Size` is not the stored size.

### Lifecycle Policies

```go
policy := &objstore.LifecyclePolicy{
    ID:               "delete-old-logs",
    Prefix:           "logs/",
    RetentionSeconds: 86400 * 30, // 30 days
    Action:           "delete",
}

// Add policy
err = client.AddPolicy(ctx, policy)
if err != nil {
    log.Fatalf("Failed to add policy: %v", err)
}

// Get all policies
policies, err := client.GetPolicies(ctx, "")
if err != nil {
    log.Fatalf("Failed to get policies: %v", err)
}

// Apply policies
result, err := client.ApplyPolicies(ctx)
if err != nil {
    log.Fatalf("Failed to apply policies: %v", err)
}
fmt.Printf("Processed %d objects\n", result.ObjectsProcessed)

// Remove policy
err = client.RemovePolicy(ctx, "delete-old-logs")
```

A policy with the action `archive` also needs `DestinationType` and `DestinationSettings`. The Unix client does not send them, so add such a policy over another protocol. `GetPolicies` returns only the ID, prefix, retention and action over every protocol: the server does not send back `DestinationType` or `DestinationSettings`. Over MCP, `RetentionSeconds` comes back in nanoseconds. Before you send such a policy again, divide the value by `1_000_000_000` and, for an `archive` policy, set the destination again.

### Replication

```go
policy := &objstore.ReplicationPolicy{
    ID:            "backup-to-s3",
    SourceBackend: "local",
    SourceSettings: map[string]string{
        "path": "/data/primary",
    },
    SourcePrefix:       "important/",
    DestinationBackend: "s3",
    DestinationSettings: map[string]string{
        "bucket": "backup-bucket",
        "region": "us-east-1",
    },
    CheckIntervalSeconds: 3600,
    Enabled:              true,
}

// Add replication policy
err = client.AddReplicationPolicy(ctx, policy)
if err != nil {
    log.Fatalf("Failed to add replication policy: %v", err)
}

// Trigger immediate replication
result, err := client.TriggerReplication(ctx, &objstore.TriggerReplicationOptions{
    PolicyID:    "backup-to-s3",
    Parallel:    true,
    WorkerCount: 4,
})
if err != nil {
    log.Fatalf("Failed to trigger replication: %v", err)
}
fmt.Printf("Synced: %d, Failed: %d\n", result.Synced, result.Failed)

// Get replication status
status, err := client.GetReplicationStatus(ctx, "backup-to-s3")
if err != nil {
    log.Fatalf("Failed to get status: %v", err)
}
fmt.Printf("Total synced: %d objects, %d bytes\n",
    status.TotalObjectsSynced, status.TotalBytesSynced)
```

The server refuses policies with a `local` source or destination unless it runs with `-replication-allow-client-local-backends`.

Not every client sends every field:

- Only gRPC sends `Encryption`. The other clients drop it without an error.
- Unix does not send `SourceBackend`, `SourceSettings` or `CheckIntervalSeconds`, and the server ignores the `ReplicationMode` it sends. Add replication policies over another protocol.
- `Parallel` and `WorkerCount` take effect only over REST. The gRPC server ignores them, and the QUIC, MCP and Unix clients do not send them.

### Archive Operations

```go
// Archive to Glacier
err = client.Archive(ctx, "old-data.zip", "glacier", map[string]string{
    "vaultName": "archive-vault",
    "region":    "us-west-2",
})
if err != nil {
    log.Fatalf("Failed to archive: %v", err)
}
```

### Health Check

```go
health, err := client.Health(ctx)
if err != nil {
    log.Fatalf("Health check failed: %v", err)
}

fmt.Println(health.Status)
```

A healthy server answers `SERVING` over gRPC and `HEALTHY` over REST and QUIC. Over MCP it answers `healthy`, over the Unix socket `ok`.

## Error Handling

The SDK provides typed sentinel errors for common scenarios. Server errors
are wrapped, so always check them with `errors.Is`:

```go
result, err := client.Get(ctx, "nonexistent-key")
if err != nil {
    switch {
    case errors.Is(err, objstore.ErrObjectNotFound):
        fmt.Println("Object does not exist")
    case errors.Is(err, objstore.ErrConnectionFailed):
        fmt.Println("Failed to connect to server")
    default:
        log.Fatalf("Unexpected error: %v", err)
    }
}
```

Available error constants:
- `ErrInvalidProtocol` - `Protocol` is empty or unknown
- `ErrConnectionFailed` - The Unix client cannot reach the socket or is closed, or the gRPC client cannot be created. A failed connection over REST, QUIC, MCP or a gRPC call returns the transport's own error without a sentinel
- `ErrObjectNotFound` - Object or policy does not exist
- `ErrInvalidConfig` - Unix socket path is empty, or a nil policy was passed to the REST or QUIC client
- `ErrStreamingNotSupported` - Declared, not returned by any client
- `ErrPolicyNotFound` - Declared, not returned by any client
- `ErrOperationFailed` - The server answered a gRPC call without success
- `ErrNotSupported` - Declared, not returned by any client
- `ErrInvalidKey` - Key is empty or blank. REST and QUIC check it only in `Get`, `Put`, `GetStream` and `PutStream`; no client checks it in `Archive`. For path components see [Check Keys First](#check-keys-first)
- `ErrInvalidData` - Data is nil in `Put` (gRPC, MCP, Unix)
- `ErrInvalidPolicyID` - Policy ID is empty or blank (gRPC, MCP, Unix)
- `ErrInvalidPolicy` - Policy is nil (gRPC, MCP, Unix)
- `ErrInvalidMetadata` - Metadata is nil in `UpdateMetadata` (gRPC, MCP, Unix)
- `ErrTimeout` - Declared, not returned by any client; a timeout surfaces as the transport's own error
- `ErrTemporaryFailure` - Returned only as part of `ErrRateLimited`
- `ErrInvalidArgument` - Server rejected the request as malformed
- `ErrUnauthenticated` - Request lacks valid credentials
- `ErrPermissionDenied` - Caller is not authorized for the operation
- `ErrAlreadyExists` - Resource being created already exists
- `ErrRateLimited` - Server throttled the request (retryable; also matches `ErrTemporaryFailure`)

Server-side failures map to the same sentinels on every transport, except in a gRPC `GetStream` (see [Streaming](#streaming)):

| Sentinel              | HTTP (REST/QUIC/MCP) | gRPC                | JSON-RPC (unix/MCP) |
| --------------------- | -------------------- | ------------------- | ------------------- |
| `ErrInvalidArgument`  | 400                  | `InvalidArgument`   | `-32602`            |
| `ErrUnauthenticated`  | 401                  | `Unauthenticated`   | `-32002`            |
| `ErrPermissionDenied` | 403                  | `PermissionDenied`  | `-32001`            |
| `ErrObjectNotFound`   | 404                  | `NotFound`          | `-32004`            |
| `ErrAlreadyExists`    | 409                  | `AlreadyExists`     | `-32005`            |
| `ErrRateLimited`      | 429                  | `ResourceExhausted` | `-32029`            |

Any other failure (5xx and unmapped codes) surfaces as a plain server error
with no sentinel attached.

## Testing

### Run Unit Tests

```bash
make test
```

### Run Tests with Coverage

```bash
make coverage
```

This generates both `coverage.txt` and `coverage.html` files.

### Run Integration Tests

```bash
make integration-test
```

Integration tests use Docker Compose to start go-objstore servers and test all operations against real servers.

## Development

### Build

```bash
make build
```

### Format Code

```bash
make fmt
```

### Lint

```bash
make lint
```

### Install Development Tools

```bash
make install-tools
```

### Clean

```bash
make clean
```

## Streaming

REST, QUIC, and gRPC clients implement the optional `Streamer` interface,
which avoids buffering the entire object body in memory.  Use a type assertion
to obtain it:

```go
// client is a REST or QUIC client. Over gRPC, GetStream has a data race; see below.
if streamer, ok := client.(objstore.Streamer); ok {
    meta, err := client.GetMetadata(ctx, "large-file.bin")
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println("Size:", meta.Size)

    rc, _, err := streamer.GetStream(ctx, "large-file.bin")
    if err != nil {
        log.Fatal(err)
    }
    defer rc.Close()
    if _, err := io.Copy(os.Stdout, rc); err != nil {
        log.Fatal(err)
    }

    f, err := os.Open("large-file.bin")
    if err != nil {
        log.Fatal(err)
    }
    defer f.Close()
    info, err := f.Stat()
    if err != nil {
        log.Fatal(err)
    }
    result, err := streamer.PutStream(ctx, "copy.bin", f, info.Size(), nil)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println("ETag:", result.ETag)
}
```

The example reads the size with `GetMetadata`. It is set over REST, QUIC, gRPC and MCP; over the Unix socket `Size` is always 0.

**Do not use `GetStream` over gRPC in a program that must be free of data races.** The call itself is the race: it returns the metadata while a goroutine that it started can still write it. To ignore the returned metadata does not help. Use REST or QUIC to stream a download. Over gRPC, `Get` has no such race, but it holds the whole object in memory.

If you do use `GetStream` over gRPC, the returned metadata is usually `nil`. A server error, such as a missing object, comes from the first `Read` and not from `GetStream`. It is the plain gRPC status error, so `errors.Is` does not match a sentinel. To stop before the end of the object, cancel the context as well as closing the reader.

Pass the exact size to `PutStream` whenever you know it. A size of `-1` means unknown, and the request then declares no length:

- Over QUIC the server stores at most `quic.max_body_size` bytes, cuts off the rest and still reports success. Use `-1` only for a stream that is certain to be within that limit.
- Over REST a stream over the server's body limit fails, but on the `gcs` backend the cut-off object is stored all the same.

With the size given, the server refuses an object over the limit before it stores any data. The limits are in [Servers](../../../docs/servers/README.md#limits).

Over gRPC, `PutStream` ignores the size. If the server does not know the streaming call, the client reads the whole body into memory and sends it with `Put`.

The tagged version `v0.9.0-alpha`, which `go get` selects by default, is older than the streaming call. Its gRPC `PutStream` always reads the whole body into memory and sends it with `Put`, so the object must also fit the server's message limit. For the behaviour described here, name a newer revision, a branch or a commit:

```bash
go get github.com/jeremyhahn/go-objstore/api/sdks/go@main
```

`RequestTimeout` covers the whole transfer of a REST or QUIC stream. Over REST the default is 30 seconds, so raise it for large objects.

The MCP and Unix clients do not implement `Streamer`.

## App-layer Auth

Set `Token`, `TenantID`, and/or `Headers` in `ClientConfig`.  The SDK
transmits the values without performing any auth logic itself.
The go-objstore server binaries authenticate by client certificate (`CertFile`,
`KeyFile`); a token needs a proxy or an embedded server that checks it.

| Field | REST / MCP, and QUIC calls that send it | gRPC | Unix |
|-------|------------------|------|------|
| `Token` | `Authorization: Bearer <token>` header | `authorization` metadata | ignored (OS peercred) |
| `TenantID` | `X-Tenant-ID` header | `x-tenant-id` metadata | ignored |
| `Headers` | added verbatim | added as metadata keys | ignored |

Every REST, MCP and gRPC call sends the three fields. Over QUIC it depends on the call:

| QUIC call | `Token`, `TenantID`, `Headers` |
|-----------|--------------------------------|
| `Put`, `Get`, `PutStream`, `GetStream` | sent |
| `Delete`, `List`, `Exists`, `GetMetadata`, `UpdateMetadata`, `Health` | not sent |
| `Archive` | sent |
| `AddPolicy`, `RemovePolicy`, `GetPolicies`, `ApplyPolicies` | sent |
| `AddReplicationPolicy`, `RemoveReplicationPolicy`, `GetReplicationPolicies`, `GetReplicationPolicy`, `TriggerReplication`, `GetReplicationStatus` | sent |

```go
config := &objstore.ClientConfig{
    Protocol: objstore.ProtocolREST,
    Address:  "localhost:8080",
    Token:    "my-service-token",
    TenantID: "tenant-42",
    Headers:  map[string]string{"X-Correlation-ID": "req-001"},
}
```

## Protocol Comparison

| Feature | gRPC | REST | QUIC | MCP | Unix |
|---------|------|------|------|-----|------|
| Object CRUD | yes | yes | yes | yes | yes |
| Metadata | yes | yes | yes | yes | yes |
| Lifecycle Policies | yes | yes | yes | yes | yes |
| Replication | yes | yes | yes | yes | yes |
| Archive | yes | yes | yes | yes | yes |
| Streaming (GetStream/PutStream) | yes | yes | yes | no | no |
| App-layer Auth (Token/TenantID) | yes | yes | [by call](#app-layer-auth) | yes | no |
| TLS | yes | yes | required | yes | no |
| HTTP/2 | yes | no | no | no | no |
| HTTP/3 | no | no | yes | no | no |
| Unix socket | no | no | no | no | yes |

## Retry Configuration

`Retry` applies to the gRPC client only; the REST, QUIC, MCP and Unix clients ignore it. `Health`, `Archive`, `GetPolicies`, `ApplyPolicies`, `GetReplicationPolicies`, `TriggerReplication`, `GetStream` and the streaming call of `PutStream` are never retried. If the server does not know the streaming call, `PutStream` sends the body with `Put`, and that `Put` follows the `Retry` setting. Backoff is exponential, and retries are **disabled by default**.

### Enable Retry with Default Settings

```go
config := &objstore.ClientConfig{
    Protocol: objstore.ProtocolGRPC,
    Address:  "localhost:50051",
    Retry: &objstore.RetryConfig{
        Enabled: true,
        // Uses defaults: MaxRetries=3, InitialBackoff=100ms, MaxBackoff=5s
    },
}

client, err := objstore.NewClient(config)
```

### Custom Retry Configuration

```go
config := &objstore.ClientConfig{
    Protocol: objstore.ProtocolGRPC,
    Address:  "localhost:50051",
    Retry: &objstore.RetryConfig{
        Enabled:        true,
        MaxRetries:     5,                     // Maximum 5 retry attempts
        InitialBackoff: 200 * time.Millisecond, // Start with 200ms backoff
        MaxBackoff:     10 * time.Second,       // Cap backoff at 10s
    },
}
```

### Custom Retryable Errors

```go
config := &objstore.ClientConfig{
    Protocol: objstore.ProtocolGRPC,
    Address:  "localhost:50051",
    Retry: &objstore.RetryConfig{
        Enabled:    true,
        MaxRetries: 3,
        RetryableErrors: []error{
            objstore.ErrConnectionFailed,
            objstore.ErrTimeout,
            objstore.ErrTemporaryFailure,
        },
    },
}
```

The retry logic automatically handles:
- Connection failures
- Timeout errors
- gRPC status codes (Unavailable, DeadlineExceeded, ResourceExhausted, Aborted)
- Common transient error patterns in error messages
- Exponential backoff with jitter to prevent thundering herd
- Context cancellation for graceful shutdown

## Configuration Options

### ClientConfig Fields

- `Protocol`: Protocol to use (REST, gRPC, QUIC, MCP, Unix)
- `Address`: Server address (host:port) or Unix socket path for ProtocolUnix
- `UseTLS`: Enable TLS encryption (REST, gRPC, MCP); without it the certificate settings are ignored. QUIC always uses TLS, Unix never
- `CertFile`: Path to client certificate; ignored unless `KeyFile` is set too
- `KeyFile`: Path to client private key; ignored unless `CertFile` is set too
- `CAFile`: Path to CA certificate
- `InsecureSkipVerify`: Skip TLS verification (testing only)
- `ConnectionTimeout`: Dial timeout (Unix, default: 10s) or idle timeout of the connection (QUIC, default: 30s); ignored by REST, gRPC and MCP
- `RequestTimeout`: Timeout for a whole request, including the transfer of the body (REST and MCP, default: 30s; QUIC and Unix, default: none); ignored by gRPC, where the context sets the limit. Over Unix, a deadline on the context replaces it, and a context without a deadline cannot cancel a running call
- `MaxRecvMsgSize`: Maximum receive message size in bytes (gRPC, default: 4 MiB)
- `MaxSendMsgSize`: Maximum send message size in bytes (gRPC, default: no practical limit)
- `MaxStreams`: Maximum concurrent streams that the server may open (QUIC); it does not limit requests
- `Retry`: Retry configuration (optional, disabled by default)
- `Token`: Bearer token sent as `Authorization: Bearer <token>` (REST/QUIC/MCP) or `authorization` metadata (gRPC); ignored by Unix client
- `TenantID`: Sent as `X-Tenant-ID` header (REST/QUIC/MCP) or `x-tenant-id` metadata (gRPC); ignored by Unix client
- `Headers`: Additional HTTP headers (REST/QUIC/MCP) or gRPC metadata key-value pairs; ignored by Unix client

### RetryConfig Fields

- `Enabled`: Enable retry logic (default: false)
- `MaxRetries`: Maximum number of retry attempts after the first call (default: 3; 0 also means 3)
- `InitialBackoff`: Initial backoff duration (default: 100ms)
- `MaxBackoff`: Maximum backoff duration (default: 5s)
- `RetryableErrors`: Sentinel errors that trigger retries (default: `ErrConnectionFailed`, `ErrTimeout`, `ErrTemporaryFailure`). The gRPC status codes and message patterns above are retried whatever the list holds

## License

This SDK is dual-licensed:

1. **GNU Affero General Public License v3.0 (AGPL-3.0)**
   - See [LICENSE](https://www.gnu.org/licenses/agpl-3.0.html)

2. **Commercial License**
   - Contact licensing@automatethethings.com for commercial licensing options

## Support

- Documentation: [https://github.com/jeremyhahn/go-objstore](https://github.com/jeremyhahn/go-objstore)
- Issues: [https://github.com/jeremyhahn/go-objstore/issues](https://github.com/jeremyhahn/go-objstore/issues)
- Commercial Support: licensing@automatethethings.com
