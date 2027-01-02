# go-objstore SDKs

> **Status: NORMATIVE** · Scope: the six client SDKs, their transports, operations and tests · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

| Language | Page | Install from |
|---|---|---|
| Go | [go/README.md](go/README.md) | `go get` |
| Python | [python/README.md](python/README.md) | this repository |
| Ruby | [ruby/README.md](ruby/README.md) | this repository |
| Rust | [rust/README.md](rust/README.md) | this repository |
| TypeScript | [typescript/README.md](typescript/README.md) | this repository |
| C# | [csharp/README.md](csharp/README.md) | this repository |

JavaScript projects use the TypeScript SDK, which compiles to ESM and CommonJS. The release workflow publishes it to npm for stable versions only. No other SDK is published to a package registry.

## Transports

The caller chooses the transport. No SDK falls back from one to another.

| Language | REST | gRPC | QUIC/HTTP3 | MCP | Unix socket |
|---|---|---|---|---|---|
| Go | yes | yes | yes | yes | yes |
| Python | yes | yes | `MISSING` | yes | yes |
| Ruby | yes | yes | `MISSING` | yes | yes |
| Rust | yes | yes | yes | yes | yes |
| TypeScript | yes | yes | `MISSING` | yes | yes |
| C# | yes | yes | yes | yes | yes |

The Python, Ruby and TypeScript SDKs export a QUIC client that sends HTTP over TCP. It cannot reach the server's QUIC listener, which is UDP only.

## Operations

Every SDK has these 19 operations, in the naming style of its language, and a close or dispose method:

- **Objects**: Put, Get, Delete, List, Exists
- **Metadata**: GetMetadata, UpdateMetadata
- **Service**: Health
- **Archive**: Archive
- **Lifecycle policies**: AddPolicy, RemovePolicy, GetPolicies, ApplyPolicies
- **Replication**: AddReplicationPolicy, RemoveReplicationPolicy, GetReplicationPolicies, GetReplicationPolicy, TriggerReplication, GetReplicationStatus

## Keep the newest backup sets

A lifecycle policy of every SDK has the number of newest complete backup sets that it keeps at any age. It is a number of sets, not of objects, and 0 means not set. All five clients send it and read it back.

| SDK | Field |
|---|---|
| Go, C# | `KeepNewest` |
| Python, Ruby, Rust | `keep_newest` |
| TypeScript | `keepNewest` |

- A client refuses a count that is not a whole number from 0 to 2147483647 before it sends a request.
- The server refuses the setting on a policy with another action than `delete`, without a retention, or with a prefix that is not empty and does not end in `/`. It also refuses two such policies whose prefixes overlap, and every such policy on `s3`, `gcs` and `azure`.
- The SDKs do not write the sets. The program that uploads the backups gives each run a new set and writes the marker `_COMPLETE` last, as [Keep the newest backup sets](../../docs/lifecycle/README.md#keep-the-newest-backup-sets) says. Without the marker no set counts as complete, and nothing below the prefix expires.

## Custom metadata on the wire

Custom metadata is a map of string to string.

| Transport | Encoding |
|---|---|
| REST | `X-Object-Metadata` header, a JSON object |
| QUIC | One `X-Meta-<key>` header for each key |
| gRPC | Message fields |

On REST, content type and content encoding use the standard HTTP headers.

## Tests

The tests run in Docker, so no language toolchain is needed on the host. From `api/sdks`:

```bash
make test               # unit tests, all languages
make integration-test   # integration tests against a server container
make test-all           # both
make test-python        # unit tests, one language
make integration-test-python
```

The one-language targets end in `go`, `python`, `ruby`, `rust`, `typescript` or `csharp`.

## License

AGPL-3.0 or a commercial license. See [LICENSE](../../LICENSE) and [LICENSE-COMMERCIAL.md](../../LICENSE-COMMERCIAL.md).
