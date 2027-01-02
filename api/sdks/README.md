# go-objstore SDKs

> **Status: NORMATIVE** · Scope: the six client SDKs, their transports, operations and tests · Last verified: 2026-12-27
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

## Start a server

From a clone of this repository:

```bash
make build-server
./bin/objstore-server -path ./data
```

REST listens on port 8080 and gRPC on port 50051, both on loopback. Add `-mcp` for MCP on port 8081, `-unix -unix-socket /tmp/objstore.sock` for the Unix socket, or `-quic -quic-self-signed` for QUIC on UDP port 4433 with a self-signed certificate.

The page of each language has its installation, examples and errors.

## Transports

The caller chooses the transport. No SDK falls back from one to another.

| Language | REST | gRPC | QUIC/HTTP3 | MCP | Unix socket |
|---|---|---|---|---|---|
| Go | yes | yes | yes | yes | in part |
| Python | yes | yes | `MISSING` | yes | in part |
| Ruby | yes | yes | `MISSING` | yes | in part |
| Rust | yes | yes | in part | yes | in part |
| TypeScript | yes | yes | `MISSING` | yes | in part |
| C# | yes | yes | yes | yes | in part |

The Python, Ruby and TypeScript SDKs export a QUIC client that sends HTTP over TCP. It cannot reach the server's QUIC listener, which is UDP only.

The server's Unix protocol has no fields for the destination of a lifecycle policy or the source backend of a replication policy, so every Unix client leaves them out. Add these policies over another transport. The Rust QUIC client cannot list objects, and more calls of the Rust Unix client leave fields out. See [Rust transport support](rust/README.md#transport-support). Read the page of your SDK for the limits of the other clients.

## Operations

Every SDK has these 19 operations, in the naming style of its language, and a close or dispose method:

- **Objects**: Put, Get, Delete, List, Exists
- **Metadata**: GetMetadata, UpdateMetadata
- **Service**: Health
- **Archive**: Archive
- **Lifecycle policies**: AddPolicy, RemovePolicy, GetPolicies, ApplyPolicies
- **Replication**: AddReplicationPolicy, RemoveReplicationPolicy, GetReplicationPolicies, GetReplicationPolicy, TriggerReplication, GetReplicationStatus

## Check keys

**Check every key before you pass it to an object call**, in every SDK and over every transport. Do not rely on the client or the server to refuse a key that breaks these rules:

- A key has at most 1024 bytes.
- It contains only the characters `a-z`, `A-Z`, `0-9`, `-`, `_`, `.` and `/`.
- It has no `..` path component.

Also refuse a `.` path component, an empty one, and a `/` at the start or end. The guides for [Go](go/README.md#check-keys-first), [Python](python/README.md#working-with-large-files) and [Ruby](ruby/README.md#object-operations) have a check as code. The Go example does not check the length.

## Custom metadata on the wire

Custom metadata is a map of string to string.

| Transport | Encoding |
|---|---|
| REST | `X-Object-Metadata` header, a JSON object |
| QUIC | One `X-Meta-<key>` header for each key |
| gRPC | Message fields |
| MCP | `metadata.custom` object in the tool arguments |
| Unix socket | `metadata.custom` object in the request `params` |

On REST and QUIC, content type and content encoding use the standard HTTP headers. On the other transports they are the metadata fields `content_type` and `content_encoding`. The QUIC server stores the custom keys in HTTP header case: `author` is stored as `Author`.

## Server limits

| Transport | Largest request |
|---|---|
| REST, MCP | 100 MiB body |
| QUIC | 100 MiB by default; the server setting `quic.max_body_size` limits object uploads |
| gRPC | 32 MiB message by default; the server setting `grpc.max_recv_msg_size` changes it |
| Unix socket | 10 MiB line |

MCP and the Unix socket carry object data as base64, so the largest object is about a quarter smaller than the limit. REST returns 100 objects per list page by default and 1000 at most.

## Tests

The tests run in containers through `docker compose`, so the host needs Docker and no language toolchain. From `api/sdks`:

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
