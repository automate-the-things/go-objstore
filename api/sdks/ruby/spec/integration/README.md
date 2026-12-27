# Integration Tests

> **Status: NORMATIVE** · Scope: go-objstore Ruby SDK integration tests · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

| File | Covers |
|---|---|
| `comprehensive_spec.rb` | The 19 operations of one table over REST and gRPC, writes over one protocol read over the other, response fields, errors, and a 10 KB object over REST. `put_stream` and `get_stream` are not covered |
| `integration_spec.rb` | Edge cases: the QUIC client, the gRPC stubs, archive over REST |

The QUIC cases are skipped: the Ruby client has no HTTP/3 implementation. An archive case is skipped when the server refuses the archive. MCP and the Unix socket are covered by the unit specs in `spec/unit`.

## Running

With Docker, from `api/sdks/ruby`:

```bash
make integration-test
```

Against a server that is already running:

```bash
bundle install
bundle exec rspec spec/integration/
bundle exec rspec spec/integration/comprehensive_spec.rb -e "health"
```

The replication cases use the `local` backend, which the server refuses from clients unless `OBJSTORE_REPLICATION_ALLOW_CLIENT_LOCAL_BACKENDS=true` is set. The archive case needs `OBJSTORE_ARCHIVE_ALLOW_CLIENT_LOCAL_DESTINATIONS=true`.

## Environment variables

| Variable | Default |
|---|---|
| `OBJSTORE_HOST` | `localhost` |
| `OBJSTORE_REST_PORT` | `8080`. The response, error and 10 KB cases of `comprehensive_spec.rb` always use 8080 |
| `OBJSTORE_GRPC_PORT` | `50051` |
| `OBJSTORE_QUIC_PORT` | `4433` |
| `OBJSTORE_BACKEND` | `local` |

A failed run can leave test policies and test objects behind. The policy IDs start with `test-`. Delete the objects by prefix: `comprehensive-test-`, `cross-list-`, `cross-proto-`, `large-streaming-`, `legacy-archive-` and `response-validation-`.

## Adding an operation

Add an entry to `OPERATION_TEST_CASES` in `comprehensive_spec.rb` with its setup, assertion and cleanup.
