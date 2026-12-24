# Rust SDK tests

> **Status: NORMATIVE** · Scope: test files of the Rust crate and how to run them · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

| File | Server needed | Content |
|---|---|---|
| `unit_tests.rs` | no | Types and clients |
| `mcp_unix_tests.rs` | no | MCP client against a mock HTTP server, Unix client against an in-process listener |
| `integration_comprehensive.rs` | yes | Every operation over REST, gRPC and QUIC, plus writes on one transport read on another |

## Run in Docker

From `api/sdks/rust`:

```bash
make test               # library tests and unit_tests.rs
make integration-test   # starts a server and runs integration_comprehensive.rs
```

`make test` does not run `mcp_unix_tests.rs`.

## Run on the host

`protoc` must be on the `PATH`.

```bash
cargo test --lib --test unit_tests --test mcp_unix_tests
```

For the integration tests, start a server with QUIC enabled, then:

```bash
cargo test --test integration_comprehensive -- --test-threads=1
```

| Variable | Default |
|---|---|
| `REST_HOST` | `localhost:8080` |
| `GRPC_HOST` | `localhost:50051` |
| `QUIC_HOST` | `localhost:4433` |

An unreachable REST or gRPC server fails the test. An unreachable QUIC server logs `[SKIP]` and the test passes, so read the output before counting QUIC as tested.

Tests in `integration_comprehensive.rs` must not carry `#[ignore]`: the integration run does not pass `--ignored`.
