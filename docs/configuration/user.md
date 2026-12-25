# Configuration: Using It

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Task-oriented guide to configuring a go-objstore server or the CLI.

## Prerequisites

- An `objstore-*` server binary or the `objstore` CLI.
- For a cloud backend (CLI and embedded use only; see [Server backends](README.md#server-backends)), credentials from the provider's usual sources.

## First run

Start the combined server on the local filesystem backend:

```bash
objstore-server -backend local -path /var/lib/objstore
```

With no other settings it uses the defaults in [servers.md](servers.md).

## Common tasks

**Change a setting.** Pick any one layer. Flag beats environment beats file beats default.

```bash
objstore-server -path /var/lib/objstore -rest-host 192.0.2.10
OBJSTORE_REST_HOST=192.0.2.10 objstore-server -path /var/lib/objstore
```

**Use a config file.** Copy `configs/objstore-server.yaml.example`, edit it, and name it:

```bash
objstore-server -config /etc/objstore/objstore.yaml
# or: OBJSTORE_CONFIG=/etc/objstore/objstore.yaml objstore-server
```

**Turn a transport off or on.** `-grpc`, `-rest`, `-quic`, `-mcp`, `-unix` (gRPC and REST are on by default; QUIC, MCP and the Unix socket are off). A boolean flag takes its value after `=`: `-grpc=false`.

**Add TLS.** Set the transport's certificate and key together (`-grpc-tls-cert` and `-grpc-tls-key`, and `-quic-tls-cert` and `-quic-tls-key`). REST and MCP have no flag: set `rest.tls_cert` and `rest.tls_key`, or `mcp.tls_cert` and `mcp.tls_key`, in the file or environment. For QUIC testing only, `-quic-self-signed`.

**Keep secrets out of files.** Supply credentials through environment variables or the cloud provider's credential chain, not flags or committed files.

**Configure the CLI.** See [cli.md](cli.md).

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| Server exits at startup naming a key | Unknown or mistyped key in the file, or a value out of range. Fix the named key. |
| Server exits naming a missing file | `-config` or `OBJSTORE_CONFIG` names a file that does not exist. |
| A transport does not start with TLS set | The certificate and key must both be given and loadable. There is no plaintext fallback. |
| A flag seems ignored | A flag overrides lower layers only when passed on the command line. Check the flag name against `-h`. |
| Server exits with a missing bucket or account name | The server binaries cannot configure a cloud backend. Embed the server package instead. |
| CLI cannot reach its backend | Run `objstore health` with the same backend flags and check the credentials with the provider's own tool. |
