# Storage Backends

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

A backend is one implementation of `common.Storage`, or of `common.Archiver` for an archive destination. An application changes backend by changing the type and its settings.

- [User guide](user.md): types, build tags, settings, examples
- [Storage layer](../storage-interface/architecture.md): the interface and its implementations
- [Buckets and multipart upload](../buckets/README.md)

## Choose a backend

| Need | Backend |
|---|---|
| Development, tests, on-premises storage on one host | `local` |
| Tests that need no disk | `memory` |
| Frequently read data | `s3`, `gcs` or `azure` |
| An existing S3-compatible service | `s3` with a custom `endpoint` |
| Long-term retention of rarely read data | `glacier` or `azurearchive`, as an archive destination |

go-objstore has no call that reads an object back from `glacier` or `azurearchive`. Restore it with the provider's own tools.

## Spread objects over several backends

`pkg/pool` picks one backend from a named pool for each new object. It is a Go
building block: no server, CLI command or facade call uses it.

`pool.NewManager()` returns the registry. `Register(name, candidates, strategy)`
adds a pool, and `Pick(ctx, name, hint)` returns the `common.Storage` to write
to. The application records which backend holds each object.

| Strategy | Picks |
|---|---|
| `RoundRobinStrategy` | Each candidate in turn |
| `LeastUtilizationStrategy` | The candidate with the fewest bytes assigned so far, from `Hint.SizeHint`; a pick without a size counts as 1 |

Both keep their counters in `State`, a `pool.StateStore` you supply; without it a
pick fails with `MissingStateStoreError`. Keep the candidate order stable across
restarts. `LeastUtilizationStrategy` starts again from zero when the number of
candidates changes.

`pool.LocalOnly(manager)` wraps a manager and refuses a pick that is not on the
`local` backend. The strategy has counted the refused pick.

Match the errors with `errors.As`, as pointers (`*pool.EmptyPoolError`):

| Error | Returned when |
|---|---|
| `InvalidPoolNameError`, `NilStrategyError`, `DuplicatePoolError` | `Register` gets an empty name, no strategy, or a name already in use |
| `PoolNotFoundError`, `EmptyPoolError` | `Pick` names an unknown pool, or a pool without candidates |
| `MissingStateStoreError` | The strategy has no `State` |
| `NonLocalCandidateError` | A `LocalOnly` manager picked a backend that has no filesystem path |

## Credentials

Credentials are go-enclave handles (`enclave.ByteAccess`), never settings
values: an access key, secret key, account key, session token or SAS token entry
in the map is rejected with `common.ErrCredentialInSettings`. Session tokens and
SAS tokens have no handle, so they cannot be passed at all. S3 reads `Key`
(access key) and `Secret` (secret key), both or neither: one alone is
`common.ErrAccessKeyNotSet` or `common.ErrSecretKeyNotSet`, and with neither it
uses the AWS default chain. A handle that cannot be read, or is empty, fails with
`common.CredentialUnavailableError`; the default chain does not replace it.
`azure` and `azurearchive` read `Secret` (account key), which is required. `gcs`
and `glacier` authenticate with the provider's default chain. See
[Protected Memory](../protected-memory/architecture.md).

The handle is the credential path wherever a credential is accepted:

- **Go API:** pass `common.Credentials` to `Configure` and the factory.
- **Server archive:** the REST, gRPC, QUIC, unix and MCP servers still accept
  credential entries in `destination_settings`; at the API boundary they are
  moved into a handle that is destroyed once the archiver is built, and the
  backend's settings hold no credential. The servers refuse a `local`
  destination by default ([Servers](../servers/README.md#keys)).
- **C library:** `ObjstoreNewStorageWithCredentials` takes the key and secret as
  buffers and copies them into a handle for the call. The caller wipes its own
  buffers. See the [C client](../c-client/README.md).
- **Replication policies:** `AddPolicy` refuses a credential in their settings.
  The embedding application supplies a `replication.CredentialProvider` that
  yields a handle per target at sync time. Without one, `s3` and `gcs` use the
  SDK default chain and `azure` cannot be used. See
  [Replication](../replication/README.md).
