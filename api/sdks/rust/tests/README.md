# Rust SDK tests

> **Status: NORMATIVE** · Scope: test files of the Rust crate and how to run them · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

| File | Server needed | Content |
|---|---|---|
| `unit_tests.rs` | no | Types and clients |
| `mcp_unix_tests.rs` | no | MCP client against a mock HTTP server, Unix client against an in-process listener |
| `integration_comprehensive.rs` | yes | Every operation over REST, gRPC and QUIC, plus writes on one transport read on another. The tests for a missing key use REST and gRPC only |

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

For the integration tests, start a server that has QUIC on and accepts local paths from clients. The archive and replication tests send such paths. From the repository root:

```bash
make build-server
./bin/objstore-server -path /tmp/objstore -quic -quic-self-signed \
  -allow-client-local-archive -replication-allow-client-local-backends
```

Then, in `api/sdks/rust`:

```bash
cargo test --test integration_comprehensive -- --test-threads=1 --nocapture
```

| Variable | Default |
|---|---|
| `REST_HOST` | `localhost:8080` |
| `GRPC_HOST` | `localhost:50051` |
| `QUIC_HOST` | `localhost:4433`, which connects to `127.0.0.1:4433` |

`QUIC_HOST` needs an IPv4 address and port, and the server certificate must cover that address. With a host name the tests connect to `127.0.0.1:4433` and use the name only to check the certificate.

An unreachable REST or gRPC server fails the test. A QUIC test that cannot connect logs `[SKIP]` and passes, so read the output before counting QUIC as tested. Cargo hides the output of a passing test unless `--nocapture` is given, and `make integration-test` does not give it. `test_close_op_quic` never connects, so it passes without `[SKIP]` even with no server. A QUIC test cannot connect when:

- the QUIC server cannot be reached;
- the server certificate is not signed by a system root, as with `-quic-self-signed`;
- the tests run with `make integration-test`: it sets `QUIC_HOST` to a host name, and no QUIC server listens on `127.0.0.1` in the test container.

With a certificate that the client accepts, `test_basic_list_quic` fails: the client cannot read the server's answer to `list`.

The archive tests fail when the server refuses the local destination, and the replication tests fail when it refuses the local backends, so keep `-allow-client-local-archive` and `-replication-allow-client-local-backends`.

The `test_basic_exists_*` tests first check that their object does not exist. If a run stops before it deletes the object, delete it from the store before the next run.

Tests in `integration_comprehensive.rs` must not carry `#[ignore]`: the integration run does not pass `--ignored`.
