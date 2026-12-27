# Standards Index

> **Status: REFERENCE** · Scope: the standards and protocols the code implements, and the package that implements each · Last verified: 2026-12-27

This folder holds no copies of the standards. Each entry names the standard, its revision where it has one, and the code. No draft is in use.

## Cryptography

The backup module (`backup/`) does its own cryptography. The packages of the main module encrypt through the interfaces in `pkg/common/encryption.go` and contain no cipher. The example adapter in `examples/encryption` uses AES-GCM.

| Standard | Use | Package |
|---|---|---|
| NIST SP 800-38D, Galois/Counter Mode (GCM) and GMAC | Sealed backup objects, with AES-256 and a random 96-bit nonce | `backup/internal/gcm`, `backup/pkg/seal` |
| NIST SP 800-38D, as above | Wrapping of data keys. The AES Key Wrap algorithms of RFC 3394 and RFC 5649 are not used | `backup/pkg/keyseam` |
| NIST SP 800-132, Password-Based Key Derivation, and RFC 8018, PKCS #5 version 2.1 | Key from a passphrase: PBKDF2 with HMAC-SHA-256 | `backup/pkg/keyseam` |
| RFC 5869, HKDF, and NIST SP 800-56C, Key-Derivation Methods | Subkeys of a data key, with SHA-256 | `backup/pkg/seal` |
| RFC 2104 and FIPS 198-1, HMAC | Keyed object identifiers, with SHA-256 | `backup/pkg/seal` |
| FIPS 180-4, Secure Hash Standard (SHA-256) | Content checksums, the tree hash of a Glacier upload, the names of key objects in a backup repository, and the gear table of the chunker | `pkg/azure`, `internal/multipart`, `pkg/glacier`, `backup/pkg/backup`, `backup/pkg/chunker`, `backup/pkg/restore`, `backup/pkg/repo` |

`make test-fips` runs the tests in the FIPS 140-3 only mode of the Go toolchain. The project holds no FIPS validation of its own.

## Transport security

| Standard | Use | Package |
|---|---|---|
| RFC 5246, TLS 1.2 | Lowest version that the REST, gRPC and MCP servers accept by default, and lowest version of the Go client SDK | `pkg/adapters`, `pkg/server/rest`, `pkg/server/grpc`, `pkg/server/mcp`, `api/sdks/go` |
| RFC 8446, TLS 1.3 | Used by the servers above when the client offers it, and the only version for QUIC | `pkg/adapters`, `pkg/server/quic`, `pkg/cli/client` |
| RFC 5280, X.509 certificates | Server certificates, and client certificates for mutual TLS | `pkg/adapters`, `pkg/server/quic`, `internal/serverconfig` |

## Protocols

| Standard | Use | Package |
|---|---|---|
| RFC 9110, HTTP Semantics | Object API: methods, status codes, and the `ETag`, `Last-Modified` and `Retry-After` headers. With the `local` and `memory` backends `Last-Modified` is correct only when the server's time zone is UTC: the header carries the server's local time labelled `GMT` | `pkg/server/rest`, `pkg/server/quic`, `pkg/server/middleware` |
| RFC 7578, `multipart/form-data` | Upload of an object as a form file | `pkg/server/rest` |
| RFC 6750, Bearer Token Usage | `Authorization` header read by the bearer token authenticator, for programs that embed the servers | `pkg/adapters` |
| RFC 6797, HTTP Strict Transport Security | Response header of the REST server, off by default. Only a program that embeds the server can turn it on, and it is sent only over TLS | `pkg/server/middleware` |
| WHATWG Fetch, CORS protocol | Browser access from other origins | `pkg/server/rest`, `pkg/server/quic` |
| RFC 9000, QUIC version 1 | QUIC server and client, through `quic-go` | `pkg/server/quic`, `pkg/cli/client`, `api/sdks/go` |
| RFC 9114, HTTP/3 | Object API over QUIC, with the ALPN value `h3` | `pkg/server/quic`, `pkg/cli/client`, `api/sdks/go` |
| RFC 9221, QUIC datagrams | Server option, off by default | `pkg/server/quic` |
| gRPC over HTTP/2 (RFC 9113) | Object API | `pkg/server/grpc` |
| gRPC health checking, `grpc.health.v1` | Health probe, always registered | `pkg/server/grpc` |
| gRPC server reflection | Service discovery, off by default | `pkg/server/grpc` |
| Protocol Buffers, `proto3` | Message format, package `objstore.v1` | `api/proto` |
| OpenAPI 3.0.3 | Description of the REST API | `api/openapi/objstore.yaml`; the routes are in `pkg/server/rest` |
| JSON-RPC 2.0 | MCP and Unix socket messages. Batch requests are not supported | `pkg/server/jsonrpc`, `pkg/server/mcp`, `pkg/server/unix` |
| Model Context Protocol, revision 2024-11-05 | MCP server: tools and resources. The transports differ from that revision: stdio messages carry a `Content-Length` header, and HTTP is a plain `POST` with a JSON reply, without server-sent events | `pkg/server/mcp` |

## Formats and algorithms

| Standard | Use | Package |
|---|---|---|
| RFC 3339 | Timestamps in server responses and CLI output. The CLI's object list and replication tables and the MCP resource text use `2006-01-02 15:04:05` or a shorter form, without a zone | `pkg/server/rest`, `pkg/server/mcp`, `pkg/server/quic`, `pkg/server/unix`, `pkg/cli` |
| RFC 9562, UUID version 4 | Request IDs that the audit log creates when a request has none | `pkg/audit` |
| Prometheus text exposition format 0.0.4 | Server metrics | `pkg/server/metrics` |
| FastCDC (Xia et al., USENIX ATC 2016) | Splitting of backup data into chunks | `backup/pkg/chunker` |
