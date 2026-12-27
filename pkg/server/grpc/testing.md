# gRPC Package Tests

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

The unit tests of `pkg/server/grpc` need no build tag, network service or credential.

## Run

```bash
# All tests of the package
go test ./pkg/server/grpc

# One test
go test ./pkg/server/grpc -run TestWithRateLimit -v

# Coverage report
go test ./pkg/server/grpc -coverprofile=coverage.out
go tool cover -html=coverage.out
```

`make test` runs the unit tests of the repository under the race detector.

## Test files

| File | Covers |
|---|---|
| `server_test.go` | Server creation, start and stop, options, calls through a real client |
| `handlers_test.go` | Object handlers and error mapping |
| `handlers_lifecycle_test.go` | Archive and lifecycle policies |
| `handlers_replication_test.go` | Replication policies, trigger and status |
| `put_stream_test.go` | `PutStream` |
| `interceptors_test.go` | Metrics, logging, recovery and authentication interceptors |
| `authz_test.go` | Authorization interceptors and the action of each method |
| `archive_local_test.go`, `replication_local_test.go` | Refusal of `local` destinations and backends named by a client |
| `wire_credentials_test.go` | Credentials in archive requests |
| `options_test.go` | Server options and TLS |
| `concurrent_race_test.go` | Concurrent authentication |
| `coverage_test.go`, `coverage_boost_test.go` | Further options, error paths and streams |

## Shared helpers

The test files are one Go package, so a helper in one file is available in all of them.

| Helper | File | Purpose |
|---|---|---|
| `initTestFacade(t, storage)` | `test_helpers_test.go` | Resets the `pkg/objstore` facade and registers `storage` as the `default` backend |
| `newTestServer(t, storage, opts...)` | `test_helpers_test.go` | `initTestFacade`, then `NewServer(opts...)` |
| `setupTestServer(t, opts...)` | `server_test.go` | Starts a server on a free loopback port over a new `mockStorage`; returns the server, a client and a cleanup function |
| `newMockStorage()` | `server_test.go` | In-memory storage |
| `errorMockStorage`, `errorPutMockStorage` | `server_test.go` | Storage that returns errors |
| `newMockLifecycleStorage()` | `handlers_lifecycle_test.go` | Storage with lifecycle policies |
| `newMockReplicationManager()`, `newMockReplicationCapableStorage()` | `handlers_replication_test.go` | Replication manager, and a storage that has one |
| `mockServerStream` | `interceptors_test.go` | A `grpc.ServerStream` for interceptor tests |
| `mockGetStream`, `errorReaderStorage` | `coverage_boost_test.go` | A `Get` stream, and a storage whose reader fails |
| `mockAuthenticator` | `coverage_test.go` | Authenticator |
| `generateTestCert(t)` | `options_test.go` | Self-signed certificate and key, PEM |

## Write a test

- The facade is global to the process. Set it up with `newTestServer`, `setupTestServer` or `initTestFacade` in every test, and do not call `t.Parallel()` in a test that uses it.
- Put a helper that several files need in `test_helpers_test.go`.
