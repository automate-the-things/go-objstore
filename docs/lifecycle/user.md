# Lifecycle Policy Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Delete or archive old objects by prefix and age. How each backend enforces a policy: [Lifecycle Management Architecture](architecture.md).

## Policy fields

| Field | CLI | REST, gRPC, QUIC, MCP, Unix | Go (`common.LifecyclePolicy`) |
|---|---|---|---|
| Identifier | `<id>` | `id` | `ID` |
| Key prefix | `<prefix>` | `prefix` | `Prefix` |
| Age | `<retention-days>` | `retention_seconds` | `Retention` |
| Action, `delete` or `archive` | `<action>` | `action` | `Action` |
| Archive destination | `archive-vault-name` setting | `destination_type`, `destination_settings`; not available over Unix | `Destination` |

What the action `archive` does depends on the backend:

- `local` and `memory` copy the object to the destination and leave the source in place.
- `s3`, `gcs` and `azure` do not use the destination. The provider moves the object itself to another storage class or tier: `GLACIER` on `s3`, `ARCHIVE` on `gcs`, the archive tier on `azure`.

`destination_type` is `glacier`, `azurearchive` or `local`. A server refuses `local` unless it runs with `-allow-client-local-archive`, and a type that is not compiled into it.

Over a Unix socket:

- `after_days` can replace `retention_seconds`. A positive `retention_seconds` wins.
- An `archive` policy is accepted without a destination, and `apply_policies` skips it without an error.

The MCP tool `objstore_get_policies` returns the age in nanoseconds in the field `retention_seconds`.

## CLI

```bash
objstore policy add cleanup-old-logs logs/ 30 delete
objstore policy list
objstore policy apply
objstore policy remove cleanup-old-logs
```

- With the `local` backend, policies are kept in `.lifecycle-policies.json` in the storage path.
- `policy apply` with a cloud backend returns an error when the bucket has a policy: the provider applies it.
- A local `archive` policy needs a CLI built with the `glacier` tag and the `archive-vault-name` setting. `archive-region` is the region of the vault; without it the backend region is used. The destination is not saved with the policy, so a later `policy apply` skips it without an error. Use `objstore archive` instead ([CLI](../cli/cli.md#archive)).
- `<retention-days>` is a whole number from 1 through 106751. The CLI does not refuse `0` or a larger number. With `0` there is no age requirement: the next `policy apply` acts on the objects under the prefix that it reaches ([one listing page](#applying-on-a-schedule)), however new they are. A larger number is stored as a different age, which can be negative and then acts like `0`. It also ignores what follows the first digits: `0.5` counts as `0`, and `12h` as 12 days.
- Add `--server` to manage a running server's policies.
- **To add a policy to a server, also set `--server-protocol grpc` or `quic`.** Over `rest`, the default, the CLI does not send the age. The server stores zero, and the next `policy apply` has no age requirement ([CLI](../cli/cli.md#policy)).
- The CLI cannot add an `archive` policy to a server: it does not send a destination.

## REST

```bash
curl -X POST http://localhost:8080/api/v1/policies \
  -H 'Content-Type: application/json' \
  -d '{"id": "cleanup-logs", "prefix": "logs/", "retention_seconds": 2592000, "action": "delete"}'

curl http://localhost:8080/api/v1/policies
curl -X POST http://localhost:8080/api/v1/policies/apply
curl -X DELETE http://localhost:8080/api/v1/policies/cleanup-logs
```

Adding a policy returns `201`. A missing `id` or `action`, a negative `retention_seconds`, or an `archive` policy without a usable destination returns `400`. A missing `retention_seconds` counts as zero: the next apply has no age requirement and acts on new objects too.

The largest safe `retention_seconds` is 9223372036. Callers must not send more: the server accepts a larger value with `201` and stores a different age, which can be negative and then acts like zero.

The reply to an apply request holds `policies_count` and `objects_processed`. An object that failed is not counted, and the status is still `200`.

A server binary keeps lifecycle policies in memory. Add them again after a restart.

The server binaries pass only the storage path to the backend, so they run on `local` or `memory`. A server that your application embeds can use a cloud backend. Over every transport except Unix it also asks for `destination_type` on an `archive` policy, although the provider does not use it.

## One writing process per directory

With the `local` backend, let only one process write to a storage directory, and configure that directory only once in it:

- The policy file is read when the backend is configured and written as a whole after each change. If two processes change policies, the last one to write wins and the change of the other is lost.
- The lock that keeps a new object's directory from being removed as empty belongs to one backend instance. A write from another process can fail.

One process does not remove every risk. Applying a policy checks the age of an object and acts on it in a later step, without a lock between the two. An object that is replaced in that time is deleted or archived although it is new. Do not write to existing keys under a policy's prefix while the policy is applied.

While a server runs on the directory, send every write and every `policy apply` to that server with `--server`. Do not run the CLI on the directory with `--backend-path`.

## Applying on a schedule

Neither the CLI nor a server binary applies policies on its own. Run the apply command from a scheduler:

```bash
# Daily at 02:00
0 2 * * * /usr/local/bin/objstore policy apply --server http://localhost:8080
```

Each run examines only the first listing page of the store, 1000 objects across all prefixes. Objects past it are not reached.

## Go

```go
policy := common.LifecyclePolicy{
    ID:        "cleanup-logs",
    Prefix:    "logs/",
    Retention: 30 * 24 * time.Hour,
    Action:    "delete",
}
if err := storage.AddPolicy(policy); err != nil {
    return err
}
```

Settings of the `local` backend:

| Setting | Default | Meaning |
|---|---|---|
| `lifecycleManagerType` | `memory` | `memory` or `persistent`; any other value fails with `ErrInvalidLifecycleManagerType` |
| `lifecyclePolicyFile` | `.lifecycle-policies.json` | Policy file of the persistent manager, below the storage path. The name cannot be used as an object key. |
| `runLifecycle` | not set | `true` applies policies every hour; `memory` manager only |
