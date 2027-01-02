# go-objstore Rust SDK

> **Status: NORMATIVE** · Scope: constructors, methods, transports and errors of the `go-objstore` crate · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Async client for the go-objstore server. The crate is `go-objstore` (imported as `go_objstore`), version 0.9.0-alpha, edition 2021.

## Install

The crate is not on crates.io. Depend on a checkout of this repository:

```toml
[dependencies]
go-objstore = { path = "../go-objstore/api/sdks/rust" }
tokio = { version = "1.35", features = ["full"] }
bytes = "1"
futures = "0.3"   # only for streaming
```

The build generates the gRPC code and needs `protoc` on the `PATH`. See [INSTALL.md](INSTALL.md).

## Quick start

### Start a server

From a clone of this repository:

```bash
make build-server
./bin/objstore-server -path ./data
```

REST listens on port 8080 and gRPC on port 50051, both on loopback. Add `-mcp` for MCP on port 8081, `-unix -unix-socket /tmp/objstore.sock` for the Unix socket, or `-quic -quic-self-signed` for QUIC on UDP port 4433 with a self-signed certificate.

### Put and get an object

```rust
use bytes::Bytes;
use go_objstore::{ListRequest, ObjectStore, ObjectStoreClient};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = ObjectStoreClient::rest("http://localhost:8080")?;

    client.put("test.txt", Bytes::from("Hello, World!"), None).await?;

    let (data, metadata) = client.get("test.txt").await?;
    println!("{} bytes, etag {:?}", data.len(), metadata.etag);

    let page = client.list(ListRequest::default()).await?;
    for object in page.objects {
        println!("{}", object.key);
    }

    client.delete("test.txt").await?;
    Ok(())
}
```

Import the `ObjectStore` trait to call the eight methods it defines.

## Constructors

The caller chooses the transport. There is no fallback from one transport to another.

| Transport | Constructor | Server default |
|---|---|---|
| REST | `ObjectStoreClient::rest(base_url)?` | `http://localhost:8080` |
| gRPC | `ObjectStoreClient::grpc(endpoint).await?` | `http://localhost:50051` |
| QUIC/HTTP3 | `ObjectStoreClient::quic(socket_addr, server_name).await?` | UDP 4433, off by default |
| MCP | `ObjectStoreClient::mcp(base_url)?`, `ObjectStoreClient::mcp_with_auth(base_url, auth)?` | `http://localhost:8081`, off by default |
| Unix socket | `ObjectStoreClient::unix(path)?` | `/var/run/objstore.sock`, off by default |

`RestClient`, `GrpcClient`, `QuicClient`, `McpClient` and `UnixClient` can also be built directly with `new`.

## Transport support

| Capability | REST | gRPC | QUIC | MCP | Unix |
|---|---|---|---|---|---|
| All 19 operations | yes | yes | all but `list` | yes | in part |
| `get_stream` / `put_stream` | streamed | buffered in memory | buffered in memory | `MISSING` | `MISSING` |
| TLS | `https://` URL | `MISSING` | always | `https://` URL | not applicable |
| Skip certificate verification | `MISSING` | `MISSING` | `QuicClient::new_with_tls` with `TlsVerification::Disabled` | `MISSING` | not applicable |
| Bearer token, tenant and extra headers | `MISSING` | `MISSING` | `MISSING` | `AuthConfig` | `MISSING` |
| Client certificate | `MISSING` | `MISSING` | `MISSING` | `MISSING` | not applicable |

Over QUIC, `list` returns `Error::Serialization` when the page has objects, and on a `local` or `memory` backend also when it has none: the client cannot read the server's answer. Use another transport to list.

These clients send or return only a part of the data, without an error:

| Call | REST | gRPC | QUIC | MCP | Unix |
|---|---|---|---|---|---|
| `put` returns an ETag | yes | only for a `put` with metadata on a `local` or `memory` backend | no | no | no |
| `get` returns | all fields | all fields | all fields | `size` only | `content_type`, `content_encoding`, `custom` |
| `get_metadata` returns | all but `content_encoding` | all fields | all fields | all fields | `content_type`, `content_encoding`, `custom` |
| `list` returns for each object | all but `content_type` and `content_encoding` | all fields | fails | key only | key, `size`, `last_modified`, `etag` |
| `list` with a `delimiter` | yes | yes | fails | ignores it | `common_prefixes` is always empty |
| `trigger_replication` uses `parallel` and `worker_count` | yes | no | no | no | no |
| `get_policies` returns the destination of an `archive` policy | no | no | no | no | no |
| `get_policies` returns `retention_seconds` in | seconds | seconds | seconds | nanoseconds | seconds |

The `list` rows apply to a server with a `local`, `memory` or `s3` backend. The `gcs` and `azure` backends list keys without metadata: over REST, `list` then fails when the page has objects, and over gRPC and Unix only the key is filled.

The Unix client also has these limits:

- `add_policy` drops the destination, so an `archive` policy is stored but never archives an object.
- `get_policies` ignores the prefix and returns every policy.
- `add_replication_policy` sends no source backend, source settings or check interval, so the policy cannot run. Use another transport.
- `get_replication_policy` and `get_replication_policies` leave the source backend, the settings of the source, the interval and the last sync time empty.
- `get_replication_status` fills only `policy_id`, `total_objects_synced`, `total_errors` and `last_sync_time`. `enabled` is always `true`.

## Limits

The server limits the size of one request. A deployment can change two of the limits: `grpc.max_recv_msg_size` for gRPC and `quic.max_body_size` for QUIC. The table gives their defaults:

| Transport | Limit | Largest object |
|---|---|---|
| REST | 100 MiB body | 100 MiB |
| gRPC | `grpc.max_recv_msg_size`, 32 MiB by default | just under the limit |
| QUIC | `quic.max_body_size`, 100 MiB by default | the same as the limit |
| MCP | 100 MiB body, base64 data | about 75 MiB |
| Unix | 10 MiB line, base64 data | about 7.5 MiB |

Check the size before a `put` over QUIC. The server stores a larger object cut off at `quic.max_body_size`, and the call still succeeds.

The client sets no time limit on a call, except that a QUIC connection closes after 30 seconds without traffic. Use `tokio::time::timeout` to set one. The server has its own limits: over REST and MCP it closes the connection when an upload or a download takes more than 60 seconds. After a timeout on a `UnixClient`, call `close()`: the late answer otherwise makes the next call fail with `InvalidResponse`.

A `QuicClient` opens a new connection for each call.

## Methods

Every method is `async` and returns `go_objstore::Result<T>`.

| Method | Returns |
|---|---|
| `put(&str, Bytes, Option<Metadata>)` | `PutResponse` |
| `get(&str)` | `(Bytes, Metadata)` |
| `delete(&str)` | `DeleteResponse` |
| `list(ListRequest)` | `ListResponse` |
| `exists(&str)` | `bool` |
| `get_metadata(&str)` | `Metadata` |
| `update_metadata(&str, Metadata)` | `()` |
| `health()` | `HealthResponse` |
| `archive(&str, String, HashMap<String, String>)` | `()` |
| `add_policy(LifecyclePolicy)` | `()` |
| `remove_policy(&str)` | `()` |
| `get_policies(Option<String>)` | `Vec<LifecyclePolicy>` |
| `apply_policies()` | `(i32, i32)`: policies, objects processed |
| `add_replication_policy(ReplicationPolicy)` | `()` |
| `remove_replication_policy(&str)` | `()` |
| `get_replication_policies()` | `Vec<ReplicationPolicy>` |
| `get_replication_policy(&str)` | `ReplicationPolicy` |
| `trigger_replication(Option<String>, bool, i32)` | `SyncResult` |
| `get_replication_status(&str)` | `ReplicationStatus` |
| `close()` | `()` |

The first eight are on the `ObjectStore` trait. The rest are on `ObjectStoreClient`.

**Check every key before you pass it to an object call.** The rules are in [Check keys](../README.md#check-keys).

### List by page

```rust
let mut request = ListRequest {
    prefix: Some("logs/".to_string()),
    max_results: Some(500),
    ..Default::default()
};
loop {
    let page = client.list(request.clone()).await?;
    for object in &page.objects {
        println!("{}", object.key);
    }
    if !page.truncated {
        break;
    }
    request.continue_from = page.next_token;
}
```

Without `max_results`, a page has 100 objects over REST and gRPC. REST returns at most 1000 per page.

### Custom metadata

```rust
use go_objstore::Metadata;
use std::collections::HashMap;

let metadata = Metadata {
    content_type: Some("text/plain".to_string()),
    custom: HashMap::from([("author".to_string(), "example".to_string())]),
    ..Default::default()
};
client.put("doc.txt", Bytes::from("text"), Some(metadata)).await?;
```

Only `content_type`, `content_encoding` and `custom` are for the caller to set. Over QUIC, custom metadata travels in HTTP headers: `put` stores the key `author` as `Author`, and `get` and `get_metadata` return every key in lower case. The client does not compress or decompress data.

### Lifecycle policy

`action` is `delete` or `archive`. An `archive` policy also needs `destination_type`.

```rust
use go_objstore::LifecyclePolicy;
use std::collections::HashMap;

client.add_policy(LifecyclePolicy {
    id: "expire-logs".to_string(),
    prefix: "logs/".to_string(),
    retention_seconds: 86400,
    action: "delete".to_string(),
    destination_type: None,
    destination_settings: HashMap::new(),
}).await?;

let (policies, objects) = client.apply_policies().await?;
```

The server runs policies only when `apply_policies` is called. One call checks only the first page of the object list, 1000 objects by default, over all prefixes. An object that the server fails to delete or archive is not in the count, and the call still succeeds.

### Archive

```rust
use std::collections::HashMap;

client.archive(
    "old.txt",
    "local".to_string(),
    HashMap::from([("path".to_string(), "/srv/archive".to_string())]),
).await?;
```

| Destination | Settings |
|---|---|
| `local` | `path` |
| `glacier` | `vaultName`, `region` |
| `azurearchive` | `accountName`, `containerName`, `accountKey` |

The server refuses a `local` destination unless `archive.allow_client_local_destinations` is true, so the example above needs that setting. `glacier` and `azurearchive` need a server built with that backend's tag.

`azurearchive` needs the storage account key in `accountKey`; without it the archive call fails. The key travels in the request, so send it only over TLS. The server uses it for that call and does not store it. `glacier` takes no credentials in settings: the server uses its own AWS credentials.

### Replication

`check_interval_seconds` must be positive: REST, QUIC and MCP refuse any other value. The server refuses a policy with a `local` source or destination unless `replication.allow_client_local_backends` is true, so this example needs that setting:

```rust
use go_objstore::{ReplicationMode, ReplicationPolicy};
use std::collections::HashMap;

client.add_replication_policy(ReplicationPolicy {
    id: "mirror".to_string(),
    source_backend: "local".to_string(),
    source_settings: HashMap::from([("path".to_string(), "/srv/a".to_string())]),
    source_prefix: String::new(),
    destination_backend: "local".to_string(),
    destination_settings: HashMap::from([("path".to_string(), "/srv/b".to_string())]),
    check_interval_seconds: 3600,
    last_sync_time: None,
    enabled: true,
    encryption: None,
    replication_mode: ReplicationMode::Transparent,
}).await?;

let result = client.trigger_replication(Some("mirror".to_string()), false, 1).await?;
println!("synced {}, failed {}", result.synced, result.failed);
```

The server replicates only when `trigger_replication` is called.

## Streaming

`get_stream` and `put_stream` are on `RestClient`, `GrpcClient` and `QuicClient`, not on `ObjectStoreClient`. Only `RestClient` moves data without holding the whole object in memory. `RestClient::get_stream` returns the stream and the metadata:

```rust
use futures::StreamExt;
use go_objstore::RestClient;

let client = RestClient::new("http://localhost:8080")?;
let (stream, _metadata) = client.get_stream("large.bin").await?;
futures::pin_mut!(stream);
while let Some(chunk) = stream.next().await {
    println!("{} bytes", chunk?.len());
}
```

## Authentication

`AuthConfig` applies to the MCP client only. It sends `Authorization: Bearer <token>`, `X-Tenant-ID` and any extra headers. A value that is not valid in an HTTP header, such as a token that ends in a newline, is left out without an error. The server binaries in this repository do not check bearer tokens, so the token is for a proxy or an embedding server that does.

```rust
use go_objstore::{AuthConfig, ObjectStoreClient};

let client = ObjectStoreClient::mcp_with_auth(
    "https://objstore.example.com",
    AuthConfig {
        token: std::env::var("OBJSTORE_TOKEN").ok(),
        ..Default::default()
    },
)?;
```

## QUIC certificates

`QuicClient::new` and `ObjectStoreClient::quic` verify the server certificate against the system roots. For a self-signed test server:

```rust
use go_objstore::{QuicClient, TlsVerification};

let client = QuicClient::new_with_tls(
    "127.0.0.1:4433".parse()?,
    "localhost",
    TlsVerification::Disabled,
).await?;
```

`TlsVerification::Disabled` accepts any certificate. Do not use it outside tests.

## Errors

```rust
use go_objstore::{Error, ObjectStore, ObjectStoreClient};

match client.get("missing.txt").await {
    Ok((data, _)) => println!("{} bytes", data.len()),
    Err(Error::NotFound(message)) => println!("not found: {message}"),
    Err(error) => return Err(error.into()),
}
```

`Error` has these variants:

- Server answer: `NotFound`, `AlreadyExists`, `InvalidArgument`, `Unauthenticated`, `Forbidden`, `RateLimited`, `OperationFailed`, `InvalidResponse`.
- Transport: `Http`, `GrpcTransport`, `GrpcStatus`, `QuicConnection`, `QuicRead`, `QuicWrite`, `H3`, `Tls`, `Io`.
- Client: `Configuration`, `InvalidUrl`, `Serialization`, `Generic`.

How a server answer becomes an error:

| Variant | HTTP status (REST, QUIC) | gRPC status | JSON-RPC code (MCP, Unix) |
|---|---|---|---|
| `InvalidArgument` | 400 | `INVALID_ARGUMENT` | -32602 |
| `Unauthenticated` | 401 | `UNAUTHENTICATED` | -32002 |
| `Forbidden` | 403 | `PERMISSION_DENIED` | -32001 |
| `NotFound` | 404 | `NOT_FOUND` | -32004 |
| `AlreadyExists` | 409 | `ALREADY_EXISTS` | -32005 |
| `RateLimited` | 429 | `RESOURCE_EXHAUSTED` | -32029 |
| `OperationFailed` | any other | none; `GrpcStatus` holds any other status | any other |

- Over REST and QUIC, the message has the HTTP status, not the text of the server. `NotFound` and `AlreadyExists` hold the key or the policy ID.
- Over REST, the server answers 404 to `get` for every failure to read the object, so `NotFound` can also mean a backend error.
- Over gRPC, `RateLimited` is also the answer to a message above the size limit.
- Over MCP, an HTTP error status gives `OperationFailed`, also for 401 and 403.

The client does not retry failed calls, with one exception: when a call fails on an open Unix connection, `UnixClient` reconnects and sends it once more. The server can then run the same call twice.

## Health

`health()` returns `HealthStatus::Serving`, `NotServing` or `Unknown`. The Unix client reports `NotServing` for a healthy server, because it does not recognise the server's `ok` status. Treat `Ok(_)` as reachable on that transport. The QUIC client reports an HTTP error status as `NotServing`, not as an error.

## Examples and tests

`examples/` holds `rest_client`, `grpc_client`, `quic_client`, `unified_client`, `mcp_unix_client` and `e2e_smoke`. Run one with `cargo run --example rest_client` against a running server. `quic_client` verifies the server certificate, so it fails against `-quic-self-signed`. `e2e_smoke` expects MCP on `127.0.0.1:18081` and the Unix socket `/tmp/objstore-test.sock`.

`make test` and `make integration-test` run in Docker. See [tests/README.md](tests/README.md).

## License

AGPL-3.0 or a commercial license. See [LICENSE](../../../LICENSE) and [LICENSE-COMMERCIAL.md](../../../LICENSE-COMMERCIAL.md).
