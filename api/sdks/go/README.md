# Go Client SDK for go-objstore

> **Status: NORMATIVE** · Scope: go-objstore Go SDK · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

[![Go Report Card](https://goreportcard.com/badge/github.com/jeremyhahn/go-objstore)](https://goreportcard.com/report/github.com/jeremyhahn/go-objstore)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](https://www.gnu.org/licenses/agpl-3.0)

Go client for a go-objstore server over REST, gRPC, QUIC/HTTP3, MCP and a Unix socket. Requires Go 1.27.4 or later.

## Installation

```bash
go get github.com/jeremyhahn/go-objstore/api/sdks/go
```

## Quick Start

### gRPC Client

```go
package main

import (
    "context"
    "fmt"
    "log"
    "time"

    objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
)

func main() {
    // Create gRPC client
    config := &objstore.ClientConfig{
        Protocol:          objstore.ProtocolGRPC,
        Address:           "localhost:50051",
        ConnectionTimeout: 10 * time.Second,
        RequestTimeout:    30 * time.Second,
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

`Close` lets the request in progress finish, so a write that the server has
done is not reported as failed. It waits for that call until the answer comes,
the context of the call ends or `RequestTimeout` passes, which applies when the
context has no deadline. Calls that wait for the connection fail at once with
`ErrConnectionFailed`, and so do calls after `Close`.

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
    fmt.Printf("Key: %s, Size: %d bytes\n", obj.Key, obj.Metadata.Size)
}

// Handle pagination
if result.Truncated {
    opts.ContinueFrom = result.NextToken
    // Continue listing...
}
```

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
if status.LastRunObjectsSynced != nil {
    fmt.Printf("Last run: %s, %d objects, error %q\n",
        status.State, *status.LastRunObjectsSynced, status.LastRunError)
}
```

Over REST and QUIC a server can answer a trigger with only a message, or with data of its
own beside it. The counts of the result are then zero, unless the data has them.

The totals cover every run, and are zero when the server does not send them. Over REST
and QUIC a server can describe only the last run. `State`, `LastRunObjectsSynced` and
`LastRunError` hold what it says of that run. `LastRunObjectsSynced` is `nil` when the
server does not send the number. For a policy that has never run a server can send only
the policy ID, and every other field then has its zero value.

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
- `ErrInvalidProtocol`
- `ErrConnectionFailed`
- `ErrObjectNotFound`
- `ErrInvalidConfig`
- `ErrStreamingNotSupported`
- `ErrPolicyNotFound`
- `ErrOperationFailed`
- `ErrNotSupported`
- `ErrInvalidKey` - Key cannot be empty
- `ErrInvalidData` - Data cannot be nil for Put operations
- `ErrInvalidPolicyID` - Policy ID cannot be empty
- `ErrInvalidPolicy` - Policy cannot be nil
- `ErrInvalidMetadata` - Metadata cannot be nil for operations requiring it
- `ErrTimeout` - Operation timeout (retryable)
- `ErrTemporaryFailure` - Temporary failure (retryable)
- `ErrInvalidArgument` - Server rejected the request as malformed
- `ErrUnauthenticated` - Request lacks valid credentials
- `ErrPermissionDenied` - Caller is not authorized for the operation
- `ErrAlreadyExists` - Resource being created already exists
- `ErrRateLimited` - Server throttled the request (retryable; also matches `ErrTemporaryFailure`)

Server-side failures map to the same sentinels on every transport:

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

The Unix and MCP clients return an error answer without a request ID as
`ErrOperationFailed`, whatever its code is. Such an answer does not say which
request it is for, so it never reads as `ErrObjectNotFound` for an object.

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
if streamer, ok := client.(objstore.Streamer); ok {
    rc, meta, err := streamer.GetStream(ctx, "large-file.bin")
    if err != nil {
        log.Fatal(err)
    }
    defer rc.Close()
    // stream rc into an io.Writer, e.g. os.Stdout or a file

    pr, pw := io.Pipe()
    go func() {
        defer pw.Close()
        // write content to pw
    }()
    result, err := streamer.PutStream(ctx, "large-file.bin", pr, -1, nil)
}
```

The MCP and Unix clients do not implement `Streamer`.

## App-layer Auth

Set `Token`, `TenantID`, and/or `Headers` in `ClientConfig`.  The SDK
transmits the values on every request without performing any auth logic itself.
The go-objstore server binaries authenticate by client certificate (`CertFile`,
`KeyFile`); a token needs a proxy or an embedded server that checks it.

| Field | REST / QUIC / MCP | gRPC | Unix |
|-------|------------------|------|------|
| `Token` | `Authorization: Bearer <token>` header | `authorization` metadata | ignored (OS peercred) |
| `TenantID` | `X-Tenant-ID` header | `x-tenant-id` metadata | ignored |
| `Headers` | added verbatim | added as metadata keys | ignored |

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
| App-layer Auth (Token/TenantID) | yes | yes | yes | yes | no |
| TLS | yes | yes | required | yes | no |
| HTTP/2 | yes | no | no | no | no |
| HTTP/3 | no | no | yes | no | no |
| Unix socket | no | no | no | no | yes |

## Retry Configuration

`Retry` applies to the gRPC client only; the REST, QUIC, MCP and Unix clients ignore it. Backoff is exponential, and retries are **disabled by default**.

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
- `UseTLS`: Enable TLS encryption
- `CertFile`: Path to client certificate
- `KeyFile`: Path to client private key
- `CAFile`: Path to CA certificate
- `InsecureSkipVerify`: Skip TLS verification (testing only)
- `ConnectionTimeout`: Timeout for establishing connection
- `RequestTimeout`: Timeout for individual requests
- `MaxRecvMsgSize`: Maximum receive message size (gRPC)
- `MaxSendMsgSize`: Maximum send message size (gRPC)
- `MaxStreams`: Maximum concurrent streams (QUIC)
- `Retry`: Retry configuration (optional, disabled by default)
- `Token`: Bearer token sent as `Authorization: Bearer <token>` (REST/QUIC/MCP) or `authorization` metadata (gRPC); ignored by Unix client
- `TenantID`: Sent as `X-Tenant-ID` header (REST/QUIC/MCP) or `x-tenant-id` metadata (gRPC); ignored by Unix client
- `Headers`: Additional HTTP headers (REST/QUIC/MCP) or gRPC metadata key-value pairs; ignored by Unix client

### RetryConfig Fields

- `Enabled`: Enable retry logic (default: false)
- `MaxRetries`: Maximum number of retry attempts (default: 3)
- `InitialBackoff`: Initial backoff duration (default: 100ms)
- `MaxBackoff`: Maximum backoff duration (default: 5s)
- `RetryableErrors`: Custom list of errors that should trigger retries (optional)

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
