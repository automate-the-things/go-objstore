# Install the Rust SDK

> **Status: NORMATIVE** · Scope: building the crate and running its examples · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

## Requirements

- A stable Rust toolchain, 1.85 or later (`rust-version` in `Cargo.toml`), with edition 2021 support.
- `protoc`, for example from the `protobuf-compiler` package. `build.rs` generates the gRPC client from `api/proto/objstore.proto`.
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

With a compiler older than the newest releases of the dependencies need, first let Cargo choose releases that fit `rust-version`:

```bash
CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback cargo update
```

`make test` builds the library this way with Rust 1.85, the lowest version, before it runs the unit tests. `LOWEST_RUST` in the `Dockerfile` names that version, and the build fails when `Cargo.toml` names another one.

## Run an example

Start a server from the repository root, with REST on 8080 and gRPC on 50051:

```bash
make build-server
./bin/objstore-server --path /tmp/objstore
```

Then, in `api/sdks/rust`:

```bash
cargo run --example rest_client
cargo run --example grpc_client
```

`quic_client` and `mcp_unix_client` need the QUIC, MCP and Unix socket listeners, which are off by default. See the [server flags](../../../docs/usage/deployment.md).

## Problems

| Symptom | Cause |
|---|---|
| Build fails with `protoc` not found | `protoc` is not on the `PATH` |
| QUIC connection times out | The QUIC listener is off, or UDP 4433 is blocked |
| QUIC certificate error | The server certificate is not signed by a system root. See [QUIC certificates](README.md#quic-certificates) |
