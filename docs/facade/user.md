# Facade: User Guide

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Task-oriented guide to storing and retrieving objects with go-objstore.

## Prerequisites

- Go, to use the library or build the CLI.
- A backend: the local filesystem, process memory for tests, or S3 (including S3-compatible stores, through the `s3` backend's `endpoint`), GCS or Azure. A cloud backend needs its build tag; see [Storage backends](../backends/user.md).

## First run

The complete walk-through is [Getting started](../getting-started.md). In short, from an application:

```go
import "github.com/jeremyhahn/go-objstore/pkg/objstore"

err := objstore.Initialize(&objstore.FacadeConfig{
    BackendConfigs: map[string]objstore.BackendConfig{
        "default": {Type: "local", Settings: map[string]string{"path": "/var/lib/objstore"}},
    },
    DefaultBackend: "default",
})
```

From a shell:

```bash
make build-cli
echo "hello" | bin/objstore put - hello.txt
bin/objstore get hello.txt
```

The CLI keeps objects in `./storage` unless `--backend-path` names another directory.

## Common tasks

| Task | Library | CLI |
|---|---|---|
| Store | `objstore.Put(key, reader)` | `objstore put <source-file> <destination-key>` |
| Fetch | `objstore.Get(key)`, then close the reader | `objstore get <key> [output-file]` (stdout when omitted) |
| List | `objstore.List(prefix)` | `objstore list [prefix]` |
| Delete | `objstore.Delete(key)` | `objstore delete <key>` |
| Use a specific backend | `objstore.PutWithContext(ctx, "backend:key", reader)`, `GetWithContext`, `DeleteWithContext` | `objstore --backend <type>`, with `local`, `s3` or `gcs` |
| Archive | `objstore.Archive(keyRef, archiver)` | `objstore archive <key> local --destination-path <dir>` |

`Put`, `Get`, `Delete` and `List` use the default backend and refuse a `backend:key` reference as an invalid key. The functions that end in `WithContext` accept one.

More: [Getting started](../getting-started.md), [Storage backends](../backends/user.md), [CLI](../cli/cli.md), [Servers](../servers/user.md). Settings for each backend and server: [Configuration](../configuration/README.md). Example programs are in [examples/](../../examples/README.md).

## Troubleshooting

| Symptom | Fix |
|---|---|
| `objstore facade not initialized` | Call `objstore.Initialize` once at startup before any other call. |
| `unknown backend type` | The binary was built without the backend's build tag; see [Storage backends](../backends/user.md). |
| `backend not found` | The name before the colon in `backend:key` is not a configured backend. |
| `invalid backend name` | Use at most 64 lowercase letters, digits and hyphens. `Initialize` does not check the names, so a name outside this rule fails only when you use it. |
| `default backend ... not found in configured backends` | `DefaultBackend` must be a key of `BackendConfigs` or `Backends`. |
| `invalid key`, `invalid key reference` or `invalid prefix` | The key was rejected by validation; see the message for the rule. |
| Reads leak file handles or connections | Close the reader returned by `Get`. |
| Cloud call fails with access denied | Check the credentials with the provider's own tool; objstore does not log them. |
| CLI cannot reach its backend | Check the credentials with the provider's own tool. In local mode `objstore health` does not contact the backend. |
