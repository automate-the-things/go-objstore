# Storage Backends

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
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

Both keep their counters in the `State` store you supply. Keep the candidate
order stable across restarts. `pool.LocalOnly(manager)` refuses a pick that has
no filesystem path.

## Credentials

Credentials are go-enclave handles (`enclave.ByteAccess`), never settings
values: an `accessKey`, `secretKey` or `accountKey` entry in the map is rejected
with `common.ErrCredentialInSettings`. S3 reads `Key` (access key) and `Secret`
(secret key), both or neither; with neither it uses the AWS default chain.
`azure` and `azurearchive` read `Secret` (account key), which is required. `gcs`
and `glacier` authenticate with the provider's default chain. See
[Protected Memory](../protected-memory/architecture.md).

The handle is the credential path wherever a credential is accepted:

- **Go API:** pass `common.Credentials` to `Configure` and the factory.
- **Server archive:** the REST, gRPC, QUIC, unix and MCP servers still accept
  credential entries in `destination_settings`; at the API boundary they are
  moved into a handle that is destroyed when the call ends, and the backend's
  settings hold no credential. The wire format is unchanged.
- **C library:** `ObjstoreNewStorageWithCredentials` takes the key and secret as
  buffers and copies them into a handle for the call. The caller wipes its own
  buffers. See the [C client](../c-client/README.md).
- **Replication policies:** do not put a credential in their settings;
  `AddPolicy` refuses it; the embedding application supplies
  a `replication.CredentialProvider` that yields a handle per target at sync
  time, and without one the SDK default chain applies. See
  [Replication](../replication/README.md).
