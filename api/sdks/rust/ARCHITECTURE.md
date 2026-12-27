# Rust SDK architecture

> **Status: NORMATIVE** · Scope: module layout and transport implementation of the Rust crate · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

## Modules

| File | Content |
|---|---|
| `src/client.rs` | `ObjectStore` trait and the `ObjectStoreClient` enum |
| `src/rest_client.rs` | `RestClient`, on `reqwest` |
| `src/grpc_client.rs` | `GrpcClient`, on `tonic` |
| `src/quic_client.rs` | `QuicClient` and `TlsVerification`, on `quinn` and `h3` |
| `src/mcp_client.rs` | `McpClient`, JSON-RPC 2.0 over HTTP |
| `src/unix_client.rs` | `UnixClient`, JSON-RPC 2.0 over a Unix socket |
| `src/jsonrpc.rs` | JSON-RPC types shared by the MCP and Unix clients (private) |
| `src/streaming.rs` | `get_stream` and `put_stream` |
| `src/auth.rs` | `AuthConfig` |
| `src/duration.rs` | Conversion of server duration strings |
| `src/types.rs` | Request and response types |
| `src/error.rs` | `Error` and `Result` |
| `src/proto/` | Generated gRPC code |

## Dispatch

`ObjectStoreClient` is an enum with one variant per transport. Each method matches on the variant and calls the same method of that client. The `ObjectStore` trait holds the eight object, metadata and health methods and is implemented by `ObjectStoreClient`. All `ObjectStoreClient` methods take `&self`.

## Code generation

`build.rs` runs `tonic_build` on `api/proto/objstore.proto` and writes the result to `src/proto/`. If `/proto/objstore.proto` exists, as in the Docker image, it reads that file instead.

## Transports

- **REST**: `put` sends the object as the raw request body, with metadata in headers.
- **gRPC**: plaintext only. `tonic` is built without a TLS feature.
- **QUIC**: HTTP/3 over TLS. Each call opens its own connection. The client verifies against the system roots unless `TlsVerification::Disabled` is set.
- **MCP**: tool calls to the server's JSON-RPC endpoint. The only client that uses `AuthConfig`.
- **Unix**: one connection guarded by a mutex, so calls on one client run one at a time. The first call opens it. When a call fails on a connection kept from an earlier call, the client connects again and sends the call once more, so the server can run it twice.

## Streaming

`RestClient` streams in both directions. `GrpcClient` and `QuicClient` collect the whole object in memory first.
