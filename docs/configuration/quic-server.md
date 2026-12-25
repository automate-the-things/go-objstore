# QUIC Server Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Two binaries serve HTTP/3 over QUIC: `objstore-quic-server`, and `objstore-server`, which also serves gRPC, REST, MCP and the Unix socket. Keys and environment variables behind the flags: [servers.md](servers.md). Flags every server shares, and which backends a server can use: [README.md](README.md).

## Flags

| `objstore-quic-server` | `objstore-server` | Default | Description |
|---|---|---|---|
| (always on) | `-quic` | `false` | Enable the QUIC server |
| `-addr` | `-quic-addr` | `127.0.0.1:4433` | UDP listen address; `0.0.0.0:4433` serves other machines |
| `-tlscert` | `-quic-tls-cert` | none | TLS certificate file |
| `-tlskey` | `-quic-tls-key` | none | TLS key file |
| `-selfsigned` | `-quic-self-signed` | `false` | Generate an in-memory self-signed certificate; testing only |
| `-maxbodysize` | none | `104857600` (100 MiB) | Largest request body, in bytes |
| `-readtimeout` | none | `30s` | Read timeout |
| `-writetimeout` | none | `30s` | Write timeout |
| `-idletimeout` | none | `60s` | Idle timeout |
| `-maxstreams` | none | `100` | Bidirectional streams per connection |

```bash
objstore-quic-server -addr 0.0.0.0:4433 -path /var/lib/objstore \
  -tlscert /etc/objstore/tls/server.crt -tlskey /etc/objstore/tls/server.key
```

## TLS

QUIC requires TLS 1.3. With neither a key pair nor the self-signed option, `objstore-quic-server` exits, and `objstore-server` logs a warning and runs without QUIC. Mutual TLS and roles are configured with the `auth.*` keys: [auth.md](auth.md).

## Protocol defaults

| Setting | Value |
|---|---|
| Idle timeout, keep-alive | 60s, 30s |
| Bidirectional and unidirectional streams | 100 each |
| Stream receive window, initial and largest | 512 KiB, 6 MiB |
| Connection receive window, initial and largest | 1 MiB, 15 MiB |
| Path MTU discovery | On |
| 0-RTT, datagrams | Off |

These are `quicserver.DefaultOptions()` (`pkg/server/quic`). Embedders change them on `quicserver.Options` and call `quicserver.New`.
