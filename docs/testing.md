# Testing Guide

> **Status: NORMATIVE** · Scope: the make targets, build tags, emulators and environment variables of the test suites · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Run every command from the repository root.

## Test types

| Type | Needs | Command |
|---|---|---|
| Unit | Go and a C compiler | `make test` |
| Backend and CLI integration | Docker | `make integration-test` |
| Server integration | Docker, `openssl` | `make test-servers` |
| Real cloud | Cloud credentials | `make test-cloud-integration` |
| SDK unit | Docker, for each `make test-sdk-<language>` too | `make test-sdks` |
| SDK integration | Docker | `make integration-test-sdks` |
| Cross-protocol conformance | Go | `make conformance-test` |
| SDK smoke over MCP and Unix | Go. Python, Ruby, TypeScript and C# are skipped when their tools are missing: `pytest`, `rspec` through `bundle`, `npx` with `api/sdks/typescript/node_modules`, and the .NET 9 SDK. The Rust one is not included; run `cargo run --example e2e_smoke` in `api/sdks/rust` | `make sdk-smoke` |
| Benchmarks | Go | `make bench` |

## Unit tests

| Target | What it does |
|---|---|
| `make test` | `test-unit`, then the tests of the backup module (`backup-test`), which fail when a package under `backup/pkg` or `backup/internal` is below `COVERAGE_THRESHOLD` |
| `make test-unit` | Tests `pkg`, `internal`, `cmd/objstorelib` and `cmd/objstore` with the race detector. Writes `coverage/unit.out` |
| `make test-fips` | Runs `coverage` and `backup-test` with `GODEBUG=fips140=only`, first with `GOFIPS140` set to `FIPS_MODULE` (default `v1.26.0`) and then with `GOFIPS140=latest` |

Unit tests use mocks or temporary directories and make no network call to a cloud.

Test one package with `go`. A backend package needs its build tag:

```bash
go test -v -tags=awss3 ./pkg/s3
```

`make test` also runs the lab-string gate in `internal/labstrings`. See [public releasability](release/public-releasability.md).

## Coverage

| Target | What it does |
|---|---|
| `make coverage` | Runs `test-unit` and fails when total coverage is below `COVERAGE_THRESHOLD` (default 89 percent) |
| `make coverage-check` | Prints coverage for each package under `pkg` and names those below 90 percent. It does not fail on them, and it does not report a failed test: a package that does not build shows 0.0 |
| `make coverage-report` | Runs `make test` and prints coverage for each function. Adds `coverage/integration.out` when that file exists |

## Integration tests with emulators

`make integration-test` runs these suites in turn. Each suite has its own `docker-compose.yml` under `test/integration/<suite>` and removes its containers when it passes.

| Target | Suite | Emulator |
|---|---|---|
| `make integration-test-local` | `local` | none |
| `make integration-test-s3` | `s3` | Floci, `http://floci:4566` |
| `make integration-test-azure` | `azure` | Azurite, `http://azurite:10000` |
| `make integration-test-gcs` | `gcs` | fake-gcs-server, `http://fake-gcs:4443` |
| `make integration-test-factory` | `factory` | none |
| `make integration-test-replication` | `replication` | none |
| `make integration-test-cli` | `cli` | none |

`make test-cli` is an alias for `make integration-test-cli`. `make test-servers` runs the `server` suite, and `make integration-test-all` runs `integration-test` and `test-servers`.

The emulator host names exist only inside the compose network, so run the S3, Azure and GCS suites through make and not with `go test` on the host. Only the S3 emulator publishes a port, on a free host port that Docker picks.

The compose files set the environment of the tests:

| Suite | Variables |
|---|---|
| `s3` | `AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `S3_ENDPOINT` |
| `azure` | `AZURE_ENDPOINT` |
| `gcs` | `STORAGE_EMULATOR_HOST` |

The tests create their bucket or container at the address in `S3_ENDPOINT` or `AZURE_ENDPOINT`, but the storage under test always uses the address in the table of suites. So another value does not point a suite at another server.

The [integration suite page](../test/integration/README.md) lists the files, tests and server settings.

## Module credentials

The devcontainer images resolve modules from the public proxy alone, unless you
name another one in `GO_BUILD_PROXY` or `GOPROXY`. `GO_BUILD_PROXY` wins when both
are set. A private module that `GOPRIVATE` names does not use the proxy. The root `Dockerfile`,
`api/sdks/go/Dockerfile` and the Dockerfiles under `test/integration` run
`go mod download` with Go's own default: it asks the public proxy first, and goes
to the source host, for example GitHub, when the proxy does not have a module.
`make integration-test-local` is a target that uses this second kind.

A public module needs no credential in either kind. For a private module, name a
credential file in `MODULE_ENV_FILE`, one `NAME=value` per line. Only the four names
below are allowed, and any other line stops the build:

```bash
GOPRIVATE=github.com/jeremyhahn/*
GIT_CONFIG_COUNT=1
GIT_CONFIG_KEY_0=url.https://x:<token>@<host>/<owner>/.insteadOf
GIT_CONFIG_VALUE_0=https://github.com/jeremyhahn/
```

When `MODULE_ENV_FILE` is not set, make takes the same four names from the
environment. The devcontainer images use the `GOPRIVATE` line of the file, so without
it go asks the public proxy for the private module.

```bash
make integration-test-local MODULE_ENV_FILE=/path/to/gomodauth.env
```

`GIT_CONFIG_VALUE_0` must be exactly `https://github.com/jeremyhahn/`. The
integration, SDK and release images get the key alone, and their Dockerfiles set
this prefix. With another one, for example `https://github.com/`, git would look
for the modules at a wrong path, so `make stage-gomodauth-secret`, which these
targets run first, stops and leaves no staged secret.

`make test-servers` does not stage the credential and does not read `MODULE_ENV_FILE`.
Its images get a key only when `GOMODAUTH_ENV` names a file that holds the value of
`GIT_CONFIG_KEY_0` and nothing else.

## Real cloud tests

These tests create real resources and can cost money.

> **Warning:** the tests delete the objects under `test/` and then delete the bucket or container, even when it existed before. On Azure this deletes every blob in the container. S3 and GCS keep a bucket that still holds other objects. The tests report no error of this cleanup, so check afterwards that nothing is left. Never name a bucket or container that is in use.

```bash
# AWS, with the default AWS credential chain
make test-cloud-s3

# Google Cloud, with application default credentials
export GOOGLE_CLOUD_PROJECT=my-project
make test-cloud-gcs

# Azure
export OBJSTORE_TEST_AZURE_ACCOUNT=myaccount
export OBJSTORE_TEST_AZURE_KEY=mykey
make test-cloud-azure
```

`make test-cloud-integration` runs all three.

| Variable | Needed | Meaning |
|---|---|---|
| `OBJSTORE_TEST_S3_BUCKET` | no | Bucket name. Default `go-objstore-integration-test` |
| `OBJSTORE_TEST_S3_REGION` | no | Bucket region. Default `us-east-1` |
| `OBJSTORE_TEST_GCS_BUCKET` | no | Bucket name. Default `go-objstore-integration-test` |
| `GOOGLE_CLOUD_PROJECT` | to create a GCS bucket | Project that owns the bucket |
| `OBJSTORE_TEST_AZURE_ACCOUNT` | yes, for Azure | Storage account name |
| `OBJSTORE_TEST_AZURE_KEY` | yes, for Azure | Storage account key |
| `OBJSTORE_TEST_AZURE_CONTAINER` | no | Container name. Default `go-objstore-integration-test` |

The targets set `OBJSTORE_TEST_REAL_S3`, `OBJSTORE_TEST_REAL_GCS` and `OBJSTORE_TEST_REAL_AZURE`. A direct `go test` run must set the matching one to `1`.

## Build tags

| Tag | Selects |
|---|---|
| none | Unit tests |
| `integration` | The suites under `test/integration` |
| `cloud_integration` | The real cloud tests |
| `conformance` | The conformance suite in `api/sdks/go` |
| `e2esmoke` | The smoke tests in `api/sdks/go` |
| `awss3`, `gcpstorage`, `azureblob`, `glacier`, `azurearchive` | A storage backend |
| `local` | Tests only: more unit tests of `pkg/replication` and `pkg/cli`, and, with `integration`, the `replication` suite. The `local` and `memory` backends are always compiled in |

Real cloud tests need the backend tag too, for example `-tags=cloud_integration,awss3`.

`GO_BUILD_TAGS` holds the tags that make passes to Go. It defaults to `local` and every backend tag. A value in the environment replaces the default too. Override it on the command line:

```bash
make build GO_BUILD_TAGS="local awss3"
```

The Dockerfiles under `test/integration` pin their own tags.

## Benchmarks

`make bench` runs `bench-local`, `bench-s3`, `bench-gcs`, `bench-azure`, `bench-factory`, `bench-common` and `bench-storagefs`. Each is also a target of its own, and runs the unit tests of its package before the benchmarks. No benchmark calls a cloud: the S3, GCS and Azure ones use a mock client.

Three targets fail at present, so `make bench` stops at `bench-s3`. Use `make -k bench` to run the others too.

| Target | Benchmark that fails | Reason |
|---|---|---|
| `bench-s3` | `BenchmarkS3AddPolicy` | The mock client does not implement the lifecycle calls, and the benchmark panics |
| `bench-azure` | `BenchmarkAzureAddPolicy` | The benchmark sets no subscription ID and resource group, which `AddPolicy` needs |
| `bench-factory` | `BenchmarkNewStorage_S3` | The target builds with the `local` tag alone, so the S3 backend is unknown |

## Lint and security gates

A gate fails with an install hint when a tool is missing. `scripts/require-tool.sh` makes that check, and `scripts/require-tool_test.sh` tests it.

| Target | Tools |
|---|---|
| `make lint` | golangci-lint 2.14.0, and `actionlint` for `.github/workflows/*.yml` |
| `make backup-lint` | `go vet`, `gofmt` and golangci-lint 2.14.0 on the backup module |
| `make lint-gates` | The version check, the tests of the build scripts and `go mod verify` in every module |
| `make security` | gosec through `scripts/gosec-scan.sh`, govulncheck, `go mod verify` and a `trivy` filesystem scan |
| `make trivy-image` | Builds the release image and scans it with `trivy`. Needs Docker |

`scripts/deps-bump_test.sh` proves that `make deps-bump` moves every requirement
that `make deps-check` refuses, in each module, and leaves the held ones alone. It
also proves that a run which fails changes no file: the updates happen in a copy,
and the tree gets the new `go.mod` and `go.sum` files only after every check. When
the replacement of these files fails halfway, the old files are put back, and an edit
that another program made is kept. An old file that cannot go back stays as
`<file>.deps-bump-old.<pid>`, and the message names it. A release younger than 7 days is not taken by
itself, but it can still come in when another update requires it. The test needs no
network and runs in `make lint-gates`.

## Writing tests

- Put a unit test next to the code, in `<file>_test.go`. Use a mock or `t.TempDir()`, never a live service.
- Put an emulator test in `test/integration/<suite>` with `//go:build integration` on its first build line.
- Put a real cloud test in `<backend>_real_cloud_test.go` with `//go:build cloud_integration && <backend tag>`. Skip it unless its `OBJSTORE_TEST_REAL_*` variable is set.
- The shared helpers are in `test/integration/common`.
- Clean up with `t.Cleanup` or `defer`, and use a unique key prefix for each test.

## Troubleshooting

Remove the containers and volumes that a failed backend or CLI suite left behind:

```bash
make clean-test-containers
```

It does not cover the `server` suite. `make test-servers` removes that suite's containers before and after each run, also when a test fails.

Each suite runs under its own compose project, so a plain `docker compose down` in the suite's folder does not find the containers that make started.
