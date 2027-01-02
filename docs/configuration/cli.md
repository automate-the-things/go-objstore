# CLI Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2027-01-02
> Conflicts with this document are defects. Fix them here first.

Configuration reference for the objstore command-line interface.

## Configuration File

The CLI loads an optional YAML config file named `.objstore.yaml`, searched in:
1. `$HOME/.objstore.yaml`
2. `./.objstore.yaml` (current directory)

Override with the `--config` flag:
```bash
objstore --config /path/to/config.yaml [command]
```

Config file keys match the global flag names:

```yaml
backend: s3
backend-bucket: my-bucket
backend-region: us-east-1
output-format: json
```

## Global Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--config` | (none) | Config file (default is `$HOME/.objstore.yaml`) |
| `--server` | (none) | Server URL for remote operations (e.g., `http://localhost:8080`) |
| `--server-protocol` | `rest` | Server protocol: `rest`, `grpc`, or `quic` |
| `--backend` | `local` | Storage backend (`local`, `s3`, `gcs`, `azure`) |
| `--backend-path` | `./storage` | Path for local backend |
| `--backend-bucket` | (none) | Bucket name for cloud backends |
| `--backend-region` | (none) | Region for cloud backends |
| `--backend-key` | (none) | Access key for cloud backends |
| `--backend-secret` | (none) | Secret key for cloud backends |
| `--backend-url` | (none) | Custom endpoint URL for cloud backends |
| `--output-format`, `-o` | `text` | Output format (`text`, `json`, `table`) |

## Backend Configuration

Configure the default backend for CLI commands:

```yaml
backend: local
backend-path: /var/lib/objstore
```

```yaml
backend: s3
backend-bucket: prod-bucket
backend-region: us-east-1
```

## Remote Server Mode

The CLI can operate against a running objstore server instead of a local
backend:

```bash
objstore --server http://localhost:8080 --server-protocol rest list
objstore --server localhost:50051 --server-protocol grpc get my/key out.txt
```

## Credentials

### Environment Variables
Cloud provider credential chains are honored as usual:
```bash
export AWS_ACCESS_KEY_ID=...
export AWS_SECRET_ACCESS_KEY=...
```

### Configuration File
```yaml
backend: s3
backend-bucket: my-bucket
backend-region: us-east-1
# Credentials from the AWS credential chain
# Never hardcode credentials in config
```

## S3 Key File

`objstore s3keys` makes and changes the key file that holds the access keys of
the S3 API. Every secret in the file is encrypted under a passphrase:

```bash
objstore s3keys init --key-file s3-keys.json --passphrase-file s3-passphrase
objstore s3keys add --key-file s3-keys.json --passphrase-file s3-passphrase
objstore s3keys list --key-file s3-keys.json --passphrase-file s3-passphrase
objstore s3keys remove <access-key-id> --key-file s3-keys.json --passphrase-file s3-passphrase
```

| Command | Description |
|---------|-------------|
| `init` | Creates the key file, mode 0600, with no access key. An existing file is left as it is |
| `add` | Makes an access key ID and a secret, adds them to the file and shows them |
| `list` | Lists the access key IDs, never a secret |
| `remove` | Removes an access key |

| Flag | Commands | Description |
|------|----------|-------------|
| `--key-file` | all | Path of the key file. Required |
| `--passphrase-file` | all | Path of the file that holds the passphrase. Required |

`list` and `remove` refuse a passphrase that does not open the key file.

Both are flags only: the config file and the environment do not set them. No
secret and no passphrase is taken as an argument or from the environment.

`add` shows the secret once, and no command shows it again. When the output is
lost, remove the access key and add another.

The passphrase is the content of its file without one line ending at the end.
The file is at most 4096 bytes long. There is no way to recover a lost
passphrase.

The commands refuse a key file or a passphrase file that is not a regular file,
that the user who runs the command does not own, or that gives the group or
others any access. A symbolic link is refused too. On a platform without these
checks, such as Windows, the commands do not work. Whoever can write the key
file can remove an access key or put back an older file; these checks are the
only guard against that.

A change is written to `<key-file>.new` first and then replaces the key file, so
a failed command leaves the old file as it was. The exception is an error that
says that the file is changed but a system crash can still undo the change: the
directory could not be synced. `add` shows the new access key in that case too.
`<key-file>.new` also keeps two
changes from running at the same time. It stays after a crash, and the next
change then fails and names it: remove it when no other change is running.

A key file whose `provider` is `xkms` is refused: the `objstore` command has the
passphrase provider only.

The commands work on local files. They open no storage backend, and `--server`
does not apply to them.

## Environment Variable Overrides

Configuration keys can be overridden with environment variables using the
`OBJECTSTORE_` prefix and the uppercased key name:

- `OBJECTSTORE_BACKEND` - Backend type
- `OBJECTSTORE_SERVER` - Server URL

A key that contains a dash (`backend-path`, `output-format` and the rest) has no
environment variable. Set it in the config file or with its flag.

## Configuration Precedence

From highest to lowest precedence:
1. Command-line flags
2. Environment variables (`OBJECTSTORE_*`)
3. Configuration file
4. Built-in defaults

## Lifecycle Persistence

For the `local` backend, the CLI uses a persistent lifecycle manager so
policies survive across CLI invocations. Policies are stored in
`.lifecycle-policies.json` in the storage path.
