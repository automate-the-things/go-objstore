# Install the Rust SDK

> **Status: NORMATIVE** · Scope: building the crate and running its examples · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

## Requirements

- A stable Rust toolchain with edition 2021 support. The crate declares no minimum version.
- `protoc`, for example from the `protobuf-compiler` package. `build.rs` generates the gRPC client from `api/proto/objstore.proto`, or from `/proto/objstore.proto` if that file exists.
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

`quic_client` and `mcp_unix_client` need the QUIC, MCP and Unix socket listeners, which are off by default. See the [server flags](../../../docs/servers/README.md#keys). `quic_client` trusts only the system roots, so it fails against a server started with `-quic-self-signed`.

## Problems

| Symptom | Cause |
|---|---|
| Build fails with `protoc` not found | `protoc` is not on the `PATH` |
| QUIC connection times out | The QUIC listener is off, or UDP 4433 is blocked |
| QUIC certificate error | The server certificate is not signed by a system root. See [QUIC certificates](README.md#quic-certificates) |
