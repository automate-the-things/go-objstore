# CLI

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

The `objstore` command stores, reads and manages objects, either in a backend it opens itself (local mode) or through a running server (`--server`).

## Install

```bash
make build-cli        # bin/objstore, every backend
go build -tags "awss3 gcpstorage azureblob glacier azurearchive" -o bin/objstore ./cmd/objstore
```

A build without tags, including `go install ./cmd/objstore`, has the `local` backend and archiver only.

## First run

These commands use a `local` backend in `./storage`, which is the default:

```bash
echo hello > hello.txt
objstore put hello.txt docs/hello.txt
objstore list docs/
objstore get docs/hello.txt
```

`put` creates the directory, `list` shows the key and size, and `get` without an output file writes the content to standard output. Use `--backend-path` for another directory.

## Global flags

| Flag | Default | Meaning |
|---|---|---|
| `--config` | none | Configuration file. Without it, `.objstore.yaml` is searched in `$HOME`, then the current directory. |
| `--server` | none | Server address: a URL with its scheme for `rest` and `quic`, `host:port` without a scheme for `grpc`. Set, every verb except `config` goes to the server and the backend is the server's. |
| `--server-protocol` | `rest` | `rest` (also `http`, `https`), `grpc` or `quic` (also `http3`). |
| `--backend` | `local` | `local`, `s3` or `gcs`. |
| `--backend-path` | `./storage` | Root directory of `local`. A leading `~` is the home directory. |
| `--backend-bucket` | none | Bucket; required for `s3` and `gcs`. |
| `--backend-region` | none | Region; required for `s3`. |
| `--backend-key`, `--backend-secret` | none | Access key pair for `s3`. Unset, the AWS default credential chain applies. A flag value is visible in the process list. |
| `--backend-url` | none | Custom endpoint of an S3-compatible store that accepts virtual-hosted requests; the CLI does not set path-style addressing. |
| `-o`, `--output-format` | `text` | `text`, `json` or `table`. |

The backend settings are validated in server mode too, so leave `--backend` at `local` with `--server`.

`azure` is accepted as a `--backend`, but no flag sets its account, so the CLI cannot open an `azure` store.

## Configuration file

The CLI loads an optional YAML file named `.objstore.yaml`, searched in `$HOME`, then in the current directory. `--config` names another file. The keys match the global flag names:

```yaml
backend: s3
backend-bucket: my-bucket
backend-region: us-east-1
output-format: json
```

Two keys have no flag: `archive-vault-name` and `archive-region`, which set the Glacier destination of a local `archive` policy ([policy](#policy)).

From highest to lowest precedence:

1. Command-line flags
2. Environment variables (`OBJECTSTORE_*`)
3. Configuration file
4. Built-in defaults

The environment variables are `OBJECTSTORE_BACKEND` and `OBJECTSTORE_SERVER`. A key that contains a dash (`backend-path`, `output-format` and the rest) has no environment variable: set it in the file or with its flag.

Do not write credentials to the file. The provider's own credential chain is honored, for example `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`.

## Verbs

| Verb | Arguments | Local mode |
|---|---|---|
| `put` | `<source-file> <destination-key>` | yes |
| `get` | `<key> [output-file]` | yes |
| `delete` | `<key>` | yes |
| `list` | `[prefix]` | yes |
| `exists` | `<key>` | yes |
| `archive` | `<key> <destination-backend>` | yes |
| `policy add` | `<id> <prefix> <retention-days> <action>` | yes |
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

Over `rest` and `quic` the server does not store the `--custom` values. Use local mode or `--server-protocol grpc` for custom metadata.

```bash
objstore put report.pdf reports/2026/report.pdf --content-type application/pdf --custom owner=finance
tar -cz ./data | objstore put - backups/data.tar.gz
```

### get

Writes the object to `output-file`, or to standard output when it is omitted or `-`. An existing output file is overwritten, and a download that fails part way leaves an incomplete file. `--metadata` (default `false`) prints the metadata instead of the content.

```bash
objstore get reports/2026/report.pdf report.pdf
objstore get reports/2026/report.pdf --metadata -o json
```

### list

The prefix is positional; an omitted prefix lists every key. The verb reads one page and does not report that more follow: up to 1000 objects from the `local` backend, also through a gRPC or QUIC server, and 100 through a REST server. Narrow the prefix, or page with the library or an SDK, for more.

Over `rest`, `list` shows size 0 and no modification time, and `get --metadata` shows no modification time, no content encoding and no custom metadata. Over `quic`, `get --metadata` shows no modification time and no custom metadata. Use local mode or `--server-protocol grpc` for these values.

`text` output is a multi-line report. Scripts read `json`: `{"count": n, "objects": [{"key", "size", "last_modified", "storage_class"}]}`. `storage_class` is left out when it is empty.

```bash
objstore list logs/ -o json | jq -r '.objects[].key'
```

### delete, exists

```bash
objstore delete logs/old.log
objstore exists logs/app.log && echo present
```

`exists` exits 0 when the object exists and 1 when it does not. Over `rest` and `quic` it also reports an object as absent when the server answers with an error.

### archive

Copies an object to an archive destination. Locally, `local` with `--destination-path` is the destination the verb can configure.

| Flag | Default | Meaning |
|---|---|---|
| `--destination-path` | none | Directory of a `local` destination. Without any `--destination-*` flag the verb uses the `--backend-*` settings, so a `local` archive of a `local` object overwrites the object with itself and removes its metadata. |
| `--destination-bucket`, `--destination-region`, `--destination-url` | none | Sent as `bucket`, `region` and `endpoint`. |
| `--destination-key`, `--destination-secret` | none | Sent as credentials for a destination that takes a key; refused in local mode. |

```bash
objstore archive reports/2025.pdf local --destination-path /srv/archive
```

The copy in a `local` destination has the content only, not the content type, content encoding or custom metadata.

No flag sets the Glacier vault or the Azure account and container, so `glacier` and `azurearchive` fail in local mode and through a server. A server refuses a `local` destination unless `archive.allow_client_local_destinations` is on.

### policy

`action` is `delete` or `archive`. In local mode, policies of the `local` backend persist in `.lifecycle-policies.json` under its root and take effect when `policy apply` runs. The server binaries do not read or write that file: they keep policies in memory, and a restart loses them. For cloud backends the provider applies them, and `policy apply` in local mode fails when the bucket has a policy.

**With a server, add policies over `grpc` or `quic`, not `rest`.** Over `rest` the CLI does not send the retention, so the server stores a retention of zero and the next `policy apply` acts on objects under the prefix however new they are. Check the retention with `policy list` before `policy apply`.

**Do not run `policy apply --server` against a server that your application embeds with the `s3` backend when the bucket has a rule whose filter is anything but a plain prefix.** The server can then delete objects that the rule never matched. See [Applying policies](../lifecycle/architecture.md#applying-policies).

`policy apply` examines only the first 1000 objects of the store, across all prefixes. When the action fails for a single object, it continues and still exits 0. Local mode prints the error to standard error; with `--server` the CLI does not show it.

A local `archive` policy needs a binary built with the `glacier` tag and `archive-vault-name` in the configuration file; `archive-region` defaults to the backend region. The policy file does not hold the destination, so a later `policy apply` skips the policy without an error and copies nothing. Use [`objstore archive`](#archive) to copy objects.

`<retention-days>` is a whole number from 1 through 106751. The CLI does not check the number or the action. What is refused depends on where the policy goes:

| `policy add` | 0 days | Negative days | Unknown action |
|---|---|---|---|
| Local mode, `grpc` | accepted | accepted | accepted |
| `quic` | accepted | refused with `400` | refused with `400` |
| `rest` | accepted | accepted, because the CLI does not send the retention: stored as 0 | accepted |

The table holds for the `local` and `memory` backends. There, an accepted retention of 0 or less makes the next `policy apply` act on objects under the prefix however new they are, and an accepted policy with an unknown action does nothing. The `s3`, `gcs` and `azure` backends refuse an unknown action themselves and raise a retention below one day to one day.

A number above 106751 does not fit into the retention, which counts nanoseconds in 64 bits. The CLI computes a different retention without an error. The numbers from 106752 through 213503 give a negative one, and a larger number can also give a positive one that is much too short. What the store then has depends on the transport, as in the table above:

| `policy add` | 106752 days | 213504 days |
|---|---|---|
| Local mode, `grpc` | accepted, stored as a negative retention | accepted, stored as 25 minutes |
| `quic` | refused with `400` | accepted, stored as 25 minutes |
| `rest` | accepted, stored as 0 | accepted, stored as 0 |

This table too holds for `local` and `memory`. There, the next `policy apply` acts on objects under the prefix that are older than the stored retention, and with a retention of 0 or less on objects however new they are. The `s3`, `gcs` and `azure` backends make one day of each of these retentions. The CLI has no setting for the path of a Unix socket, so it cannot add a policy over one.

Text after the number is ignored, so `1.9` and `1w` both mean one day.

With `--server`, `policy add` with the `archive` action fails, because the CLI does not send a destination. Send the policy with the REST API ([Lifecycle](../lifecycle/user.md#policy-fields)).

```bash
objstore policy add cleanup-logs logs/ 30 delete
objstore policy list
objstore policy apply
objstore policy remove cleanup-logs
```

### replication

| Flag of `replication add` | Default | Meaning |
|---|---|---|
| `--source-bucket`, `--source-region`, `--source-path` | none | Source backend settings. |
| `--dest-bucket`, `--dest-region`, `--dest-path` | none | Destination backend settings. |
| `--prefix` | none | Replicate only keys under this prefix. |
| `--interval` | `1h` | Check interval, a Go duration. |
| `--mode` | `transparent` | `transparent` or `opaque`. |
| `--backend-key`, `--source-dek`, `--dest-dek` | none | Key IDs for the policy's encryption block. They do not turn on encryption: see [Encryption](../replication/README.md#encryption). |

Use `--server-protocol grpc` for these verbs. Over gRPC the CLI does not send `--mode` or the key flags: the server uses `transparent`, and `list` and `get` show an empty mode. Over `rest`, `add`, `list` and `status` fail. Over `quic`, `list` and `status` fail, and `add` stores a wrong interval. Over both, `trigger` runs but prints zero counts, and `get` shows a wrong interval. Send other fields with the REST API ([Replication](../replication/README.md#rest)).

A server refuses a policy with a `local` source or destination unless `replication.allow_client_local_backends` is on.

`trigger` without an ID runs every enabled policy. The server binaries do not replicate in the background: a policy runs when it is triggered, whatever its interval.

```bash
objstore --server 127.0.0.1:50051 --server-protocol grpc replication add to-dr s3 gcs \
  --source-bucket data --source-region us-east-1 --dest-bucket data-dr
objstore --server 127.0.0.1:50051 --server-protocol grpc replication list
objstore --server 127.0.0.1:50051 --server-protocol grpc replication trigger to-dr
objstore --server 127.0.0.1:50051 --server-protocol grpc replication status to-dr
objstore --server 127.0.0.1:50051 --server-protocol grpc replication remove to-dr
```

An `s3` destination works only with a `local` source ([Policy fields](../replication/README.md#policy-fields)). A policy between two local directories, from start to end, is in [First policy](../replication/README.md#first-policy).

### health, config

`health` with `--server` asks the server. In local mode it does not contact the backend. `config` prints the backend settings and the output format, and shows at most the first four characters of each credential. It does not print the server, its protocol or the archive settings.

## Server mode

Prefer `grpc`. Over `rest`, which is the default, `policy add` and the replication verbs do not work correctly, and listings lack sizes and times ([list](#list), [policy](#policy), [replication](#replication)).

```bash
objstore --server http://127.0.0.1:8080 put app.log logs/app.log
objstore --server 127.0.0.1:50051 --server-protocol grpc get logs/app.log app.log
objstore --server https://objstore.example.com:4433 --server-protocol quic health
```

The CLI has no settings for client certificates or tokens, so use `grpc` only with a server on the same host. It cannot reach a server that requires authentication or a gRPC listener that uses TLS. HTTPS and QUIC certificates are verified against the system roots.

Over `rest` and `quic` a request fails after 30 seconds, transfer included, and `put` reads the whole file into memory. Use `grpc` for large objects.

A server accepts only letters, digits, `-`, `_`, `.` and `/` in a key; local mode accepts more characters. Over `rest` and `quic` the CLI puts the key into the URL without escaping it, so it is cut at a `?` or `#`: `delete 'a?b'` deletes `a`.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success; for `exists`, the object exists. |
| 1 | Any failure; for `exists`, also an absent object. |

Errors go to standard error. The message appears in the selected output format and again as plain text, with the usage of the verb, so scripts test the exit code instead of parsing it.
