# Integration Tests

> **Status: NORMATIVE** · Scope: the suites under `test/integration`, their commands and settings · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

These suites run the backends, the CLI and the servers in Docker containers. They need Docker with the `docker compose` plugin. `make test-servers` also needs `openssl` on the host.

The [testing guide](../../docs/testing.md) covers unit tests, coverage, build tags and the real cloud tests.

## Suites

Run every command from the repository root.

| Folder | Command | Tests |
|---|---|---|
| `local` | `make integration-test-local` | Local backend |
| `s3` | `make integration-test-s3` | S3 backend against Floci |
| `azure` | `make integration-test-azure` | Azure Blob backend against Azurite |
| `gcs` | `make integration-test-gcs` | GCS backend against fake-gcs-server |
| `factory` | `make integration-test-factory` | Backend factory |
| `replication` | `make integration-test-replication` | Replication between local backends, with and without encryption |
| `cli` | `make integration-test-cli` | `objstore` commands, configuration sources and output formats |
| `server` | `make test-servers` | gRPC, REST, QUIC and MCP servers, and the CLI against them |

`make integration-test` runs every suite except `server`. `make integration-test-all` runs them all.

`common` holds the helpers that the backend suites share. It has no tests of its own.

## Layout

Each suite folder has its Go tests, a `docker-compose.yml` and a `Dockerfile`. The `server` folder has one Dockerfile for each server (`Dockerfile.grpc`, `Dockerfile.rest`, `Dockerfile.quic`, `Dockerfile.mcp`), one for the tests (`Dockerfile.test`) and `generate-certs.sh`.

| File in `server` | Covers |
|---|---|
| `grpc_test.go` | Health, put, get, delete, list, exists, metadata, concurrency and errors |
| `rest_test.go` | Health, put, get, HEAD, delete, list, metadata, CORS, concurrency, errors and API versioning |
| `rest_ipv6_test.go` | A REST server that listens on an IPv6 host |
| `quic_test.go` | Health, put, get, TLS requirement, concurrency, stream multiplexing and a comparison with HTTP/2 |
| `mcp_test.go` | JSON-RPC compliance, the tool list, the object tools, resources and concurrency |
| `cli_test.go` | The CLI against the running servers, its output formats and standard input |

The files in `s3`, `azure` and `gcs` named `*_real_cloud_test.go` use real accounts. The emulator targets do not run them.

## Server suite

`make test-servers` writes a self-signed certificate to `test/integration/server/certs`, starts the four servers, runs the tests in a fifth container and removes the containers. Git ignores the `certs` folder.

The compose file sets these variables for the tests:

| Variable | Value in compose | Default in the code |
|---|---|---|
| `GRPC_SERVER_ADDR` | `grpc-server:50051` | `localhost:50051` |
| `REST_SERVER_ADDR` | `http://rest-server:8080` | `http://localhost:8080` |
| `QUIC_SERVER_ADDR` | `https://quic-server:4433` | `https://localhost:4433` |
| `MCP_SERVER_ADDR` | `http://mcp-server:8081` | `http://localhost:8081` |
| `CERT_FILE` | `/certs/server.crt` | `/certs/server.crt` |
| `SSL_CERT_FILE` | `/certs/server.crt` | none. Go reads it for the trusted certificates |

The defaults let you run one test against servers that you started yourself. Every test of this suite needs the gRPC server, because the suite connects to it first and stops when it cannot. A QUIC test also needs `CERT_FILE` with the certificate of your server. The tests in `cli_test.go` run only in the compose container: their server names, the binary `/usr/local/bin/objstore` and the folder `/app` are fixed.

```bash
make build-server
./bin/objstore-server -path ./data
```

In a second terminal:

```bash
go test -v -tags=integration,local ./test/integration/server -run TestRESTPutObject
```

Server settings are in the pages for [gRPC](../../docs/servers/README.md#grpc), [REST](../../docs/servers/README.md#rest), [QUIC](../../docs/servers/README.md#quic) and [MCP](../../docs/servers/README.md#mcp).

## CLI suite

The tests use the `objstore` binary on the `PATH`, then the one in `bin/`. When there is none, they build it. They do not check that a binary they find is current. The [CLI page](../../docs/cli/cli.md) lists the commands and the `OBJECTSTORE_*` variables.

## Add a test

1. Put the test in the folder of its suite, with `//go:build integration` on its first build line.
2. Name it `Test<Suite><Feature>`.
3. Use keys that no other test uses, and delete them at the end.
4. Run the suite's make target. It rebuilds the image, so it tests the current source.

For a new suite, add its folder with a `Dockerfile` and a `docker-compose.yml`, add its target, add the folder name to `IT_SUITES` and add the target to the prerequisites of `integration-test` in the `Makefile`.

## Troubleshooting

| Problem | Action |
|---|---|
| Containers remain after a failed run | `make clean-test-containers`. It covers every suite except `server` |
| `server` containers remain after an interrupted run | Run `make test-servers` again. It removes the old containers first |

Make gives each suite its own compose project name, so a plain `docker compose logs` or `docker compose down` in a suite's folder does not find its containers.
