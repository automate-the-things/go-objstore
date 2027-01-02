# Usage: CLI

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

The `objstore` command stores, reads and manages objects, either in a backend it opens itself (local mode) or through a running server (`--server`). The configuration file and precedence are in [../configuration/cli.md](../configuration/cli.md).

## Install

```bash
make build-cli        # bin/objstore, every backend
go build -tags "awss3 gcpstorage azureblob glacier azurearchive" -o bin/objstore ./cmd/objstore
```

A build without tags, including `go install ./cmd/objstore`, has the `local` backend and archiver only.

## Global flags

| Flag | Default | Meaning |
|---|---|---|
| `--config` | none | Configuration file. Without it, `.objstore.yaml` is searched in `$HOME`, then the current directory. |
| `--server` | none | Server address. Set, every verb goes to the server and the backend is the server's. |
| `--server-protocol` | `rest` | `rest`, `grpc` or `quic`. |
| `--backend` | `local` | `local`, `s3` or `gcs`. |
| `--backend-path` | `./storage` | Root directory of `local`. |
| `--backend-bucket` | none | Bucket; required for `s3` and `gcs`. |
| `--backend-region` | none | Region; required for `s3`. |
| `--backend-key`, `--backend-secret` | none | Access key pair. Unset, the provider's default credential chain applies. A flag value is visible in the process list. |
| `--backend-url` | none | Custom endpoint of an S3-compatible store that accepts virtual-hosted requests; the CLI does not set path-style addressing. |
| `-o`, `--output-format` | `text` | `text`, `json` or `table`. |

The backend settings are validated in server mode too, so leave `--backend` at `local` with `--server`.

`OBJECTSTORE_BACKEND` and `OBJECTSTORE_SERVER` override the configuration file. Set the hyphenated keys by flag or file.

## Verbs

| Verb | Arguments | Local mode |
|---|---|---|
| `put` | `<source-file> <destination-key>` | yes |
| `get` | `<key> [output-file]` | yes |
| `delete` | `<key>` | yes |
| `list` | `[prefix]` | yes |
| `exists` | `<key>` | yes |
| `archive` | `<key> <destination-backend>` | yes |
| `policy add` | `<id> <prefix> <retention-days> <action>`, `--keep-newest n` | yes |
| `policy remove` | `<id>` | yes |
| `policy list` | none | yes |
| `policy apply` | none | `local` backend only |
| `replication add` | `<id> <source-backend> <destination-backend>` | no, needs `--server` |
| `replication remove`, `replication get`, `replication status` | `<id>` | no, needs `--server` |
| `replication list` | none | no, needs `--server` |
| `replication trigger` | `[policy-id]` | no, needs `--server` |
| `health` | none | yes |
| `config` | none | yes |

### put

| Flag | Default | Meaning |
|---|---|---|
| `--content-type` | none | MIME type stored with the object. |
| `--content-encoding` | none | Content encoding stored with the object. |
| `--custom` | none | Custom metadata, `key=value,key2=value2`. |

A source of `-` reads standard input.

```bash
objstore put report.pdf reports/2026/report.pdf --content-type application/pdf --custom owner=finance
tar -cz ./data | objstore put - backups/data.tar.gz
```

### get

Writes the object to `output-file`, or to standard output when it is omitted or `-`. `--metadata` (default `false`) prints the metadata instead of the content.

```bash
objstore get reports/2026/report.pdf report.pdf
objstore get reports/2026/report.pdf --metadata -o json
```

### list

The prefix is positional; an omitted prefix lists every key. The verb reads one page and does not report that more follow: up to 1000 objects from the `local` backend, 100 through a REST server. Narrow the prefix, or page with the library or an SDK, for more.

`text` output is a multi-line report. Scripts read `json`: `{"count": n, "objects": [{"key", "size", "last_modified", "storage_class"}]}`.

```bash
objstore list logs/ -o json | jq -r '.objects[].key'
```

### delete, exists

```bash
objstore delete logs/old.log
objstore exists logs/app.log && echo present
```

`exists` exits 0 when the object exists and 1 when it does not.

### archive

Copies an object to an archive destination. Locally, `local` with `--destination-path` is the destination the verb can configure.

| Flag | Default | Meaning |
|---|---|---|
| `--destination-path` | none | Directory of a `local` destination. |
| `--destination-bucket`, `--destination-region`, `--destination-url` | none | Sent as `bucket`, `region` and `endpoint`. |
| `--destination-key`, `--destination-secret` | none | Sent as destination credentials; refused in local mode. |

```bash
objstore archive reports/2025.pdf local --destination-path /srv/archive
```

No flag sets the Glacier vault or the Azure account and container, so `glacier` and `azurearchive` fail in local mode. A server refuses a `local` destination unless `archive.allow_client_local_destinations` is on.

### policy

`action` is `delete` or `archive`. Policies of the `local` backend persist in `.lifecycle-policies.json` under its root and take effect when `policy apply` runs. For cloud backends the provider applies them, and `policy apply` without a server fails if the backend has a policy.

Without a server, `policy add` with the action `archive` needs a binary built with the `glacier` tag and `archive-vault-name` in the configuration file; `archive-region` defaults to the backend region. The destination is always AWS Glacier. The policy file of the `local` backend does not keep the destination, so `policy apply` without a server archives nothing for such a policy: its objects stay, and the command applies the other policies and then fails with an error that names it.

```bash
objstore policy add cleanup-logs logs/ 30 delete
objstore policy list
objstore policy apply
objstore policy remove cleanup-logs
```

| Flag of `policy add` | Default | Meaning |
|---|---|---|
| `--keep-newest` | `0` (off) | Number of the newest complete backup sets to keep at any age. |

```bash
# Five days, and always the newest complete backup set
objstore policy add expire-backups backups/db/ 5 delete --keep-newest 1
```

`--keep-newest` counts backup sets, not objects, and an older set goes only as a whole. [Keep the newest backup sets](../lifecycle/README.md#keep-the-newest-backup-sets) says what a set is and when it is complete.

- The count is a whole number from 0 to 2147483647. The command refuses any other value, such as `-1` or `1x`.
- A policy with a count needs the action `delete` and a prefix that is empty or ends in `/`. Its prefix must not overlap that of another policy with a count.
- The `s3`, `gcs` and `azure` backends refuse a policy with a count.
- `policy list` shows a count above zero: `Keep newest: 1` in `text`, the column `Keep newest` in `table` and `keep_newest` in `json`. A policy without one shows nothing about it.
- With `--server`, the server must know the setting. An older server ignores the count and stores a policy that deletes by age alone. Upgrade the server first, and do not set a count on one that you cannot upgrade.

With `--server`, `policy apply` asks the server to run the pass. Without it, the CLI runs the pass itself. This local pass works as follows:

- It works on the `local` backend only.
- It goes through the whole listing in pages of 1000 objects, and acts on one page before it lists the next. The page size does not limit how many objects a pass deletes: it deletes every object that is due.
- It deletes an object only if it is still the one it listed.
- It archives nothing, because the policy file does not keep the destination of an `archive` policy. It names each such policy in its error and exits with a failure, also when none of the policy's objects is due.
- If one object cannot be deleted, the pass prints the error, goes on with the next object, and still exits 0.
- It waits up to ten seconds for the store lock. If another process still holds the lock then, the pass ends with an error. Run it again later. It waits for the archive lock in the same way.

See [How a pass archives](../lifecycle/README.md#how-a-pass-archives) for a pass that has a destination, and [Several processes on one directory](../lifecycle/README.md#several-processes-on-one-directory) for the two locks.

### replication

| Flag of `replication add` | Default | Meaning |
|---|---|---|
| `--source-bucket`, `--source-region`, `--source-path` | none | Source backend settings. |
| `--dest-bucket`, `--dest-region`, `--dest-path` | none | Destination backend settings. |
| `--prefix` | none | Replicate only keys under this prefix. |
| `--interval` | `1h` | Check interval, a Go duration. |
| `--mode` | `transparent` | `transparent` or `opaque`. |
| `--backend-key`, `--source-dek`, `--dest-dek` | none | Encryption key IDs for the backend, source and destination layers. |

`trigger` without an ID runs every policy. The server binaries do not replicate in the background: a policy runs when it is triggered, whatever its interval.

```bash
objstore --server http://127.0.0.1:8080 replication add to-dr s3 s3 \
  --source-bucket data --source-region us-east-1 --dest-bucket data-dr --dest-region us-west-2
objstore --server http://127.0.0.1:8080 replication trigger to-dr
objstore --server http://127.0.0.1:8080 replication status to-dr
```

### health, config

`health` with `--server` asks the server. In local mode it does not contact the backend. `config` prints the effective settings with credentials masked.

## Server mode

```bash
objstore --server http://127.0.0.1:8080 list logs/
objstore --server 127.0.0.1:50051 --server-protocol grpc get logs/app.log app.log
objstore --server https://objstore.example.com:4433 --server-protocol quic health
```

The CLI has no flag for a client certificate or token, and its gRPC connection is plaintext, so it cannot reach a server that requires authentication or a gRPC listener that uses TLS. HTTPS and QUIC certificates are verified against the system roots.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success; for `exists`, the object exists. |
| 1 | Any failure; for `exists`, also an absent object. |

Errors go to standard error in the selected output format.
