# go-objstore Rust SDK

> **Status: NORMATIVE** · Scope: constructors, methods, transports and errors of the `go-objstore` crate · Last verified: 2026-12-23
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
| All 19 operations | yes | yes | yes | yes | yes |
| `get_stream` / `put_stream` | streamed | buffered in memory | buffered in memory | `MISSING` | `MISSING` |
| TLS | `https://` URL | `MISSING` | always | `https://` URL | not applicable |
| Skip certificate verification | `MISSING` | `MISSING` | `TlsVerification::Disabled` | `MISSING` | not applicable |
| Bearer token, tenant and extra headers | `MISSING` | `MISSING` | `MISSING` | `AuthConfig` | `MISSING` |
| Client certificate | `MISSING` | `MISSING` | `MISSING` | `MISSING` | not applicable |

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

### List by page

```rust
let mut request = ListRequest {
    prefix: Some("logs/".to_string()),
    max_results: Some(100),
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
    provider_only: false,
    keep_newest: 0,
}).await?;

let (policies, objects) = client.apply_policies().await?;
```

The server runs policies only when `apply_policies` is called.

`get_policies` sets `provider_only` on a policy that does not state its rule in full, so only the storage provider can apply it; `add_policy` refuses such a policy with `Error::InvalidArgument`, before it sends a request.

`keep_newest` is a number of backup sets, not of objects. A `delete` policy with it above 0 keeps that many of the newest complete sets below its prefix, which must be empty or end in `/`, at any age. The code that uploads the backups writes each set and its `_COMPLETE` marker as [Keep the newest backup sets](../../../docs/lifecycle/README.md#keep-the-newest-backup-sets) says. A listed policy without the count has 0, and `add_policy` refuses a negative count with `Error::InvalidArgument`.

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
| `azurearchive` | `accountName`, `containerName` |

The server refuses credentials in settings, and serves a destination only when it was built with that backend's tag.

### Replication

`check_interval_seconds` is required by the server.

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

`AuthConfig` applies to the MCP client only. It sends `Authorization: Bearer <token>`, `X-Tenant-ID` and any extra headers. The server binaries in this repository do not check bearer tokens, so the token is for a proxy or an embedding server that does.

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

The client does not retry failed calls. `UnixClient` reconnects and sends the call once more when the server closed an idle connection.

## Health

`health()` returns `HealthStatus::Serving`, `NotServing` or `Unknown`. The Unix client reports `NotServing` for a healthy server, because it does not recognise the server's `ok` status. Treat `Ok(_)` as reachable on that transport.

## Examples and tests

`examples/` holds `rest_client`, `grpc_client`, `quic_client`, `unified_client`, `mcp_unix_client` and `e2e_smoke`. Run one with `cargo run --example rest_client` against a running server.

`make test` and `make integration-test` run in Docker. See [tests/README.md](tests/README.md).

## License

AGPL-3.0 or a commercial license. See [LICENSE](../../../LICENSE) and [LICENSE-COMMERCIAL.md](../../../LICENSE-COMMERCIAL.md).
