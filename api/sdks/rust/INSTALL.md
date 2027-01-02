# Install the Rust SDK

> **Status: NORMATIVE** · Scope: building the crate and running its examples · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

## Requirements

- Rust 1.88 or later to build the library, and Rust 1.95 or later to build the examples and tests, with a C compiler. The crate itself declares no minimum version. These are the versions that the newest matching dependencies need on 2026-12-27. The repository has no `Cargo.lock`, so a new release of a dependency can need a later toolchain.
- `protoc`, for example from the `protobuf-compiler` package. `build.rs` generates the gRPC client from `api/proto/objstore.proto`, or from `/proto/objstore.proto` if that file exists.
- Go 1.27.4 or later and `make`, only to build the server for the examples.
- Docker with Compose, only for `make test` and `make integration-test`.

## Add the dependency

The crate is not on crates.io. Point to a checkout:

```toml
[dependencies]
go-objstore = { path = "../go-objstore/api/sdks/rust" }
```

## Build

```bash
cd api/sdks/rust
cargo build
```

## Run an example

Start a server from the repository root, with REST on 8080 and gRPC on 50051. `grpc_client` adds a replication policy with local paths, which the server refuses without the last flag:

```bash
make build-server
./bin/objstore-server --path /tmp/objstore -replication-allow-client-local-backends
```

Then, in `api/sdks/rust`:

```bash
cargo run --example rest_client
cargo run --example grpc_client
```

`quic_client` and `mcp_unix_client` need the QUIC, MCP and Unix socket listeners, which are off by default. See the [server flags](../../../docs/servers/README.md#keys). `quic_client` trusts only the system roots, so its calls fail against a server started with `-quic-self-signed`. Both examples print a failed call and still exit with status 0, so read the output.

## Problems

| Symptom | Cause |
|---|---|
| Build fails with `protoc` not found | `protoc` is not on the `PATH` |
| QUIC connection times out | The QUIC listener is off, or UDP 4433 is blocked |
| QUIC certificate error | The server certificate is not signed by a system root, or it does not cover the server name given to the client (`localhost` in `quic_client`). See [QUIC certificates](README.md#quic-certificates) |
