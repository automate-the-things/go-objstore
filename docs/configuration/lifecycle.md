# Lifecycle Policy Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-24
> Conflicts with this document are defects. Fix them here first.

Delete or archive old objects by prefix and age. How each backend enforces a policy: [Lifecycle Management Architecture](../architecture/lifecycle.md).

## Policy fields

| Field | CLI | REST, gRPC, QUIC, MCP, Unix | Go (`common.LifecyclePolicy`) |
|---|---|---|---|
| Identifier | `<id>` | `id` | `ID` |
| Key prefix | `<prefix>` | `prefix` | `Prefix` |
| Age | `<retention-days>` | `retention_seconds` | `Retention` |
| Action, `delete` or `archive` | `<action>` | `action` | `Action` |
| Archive destination | `archive-vault-name` setting | `destination_type`, `destination_settings` | `Destination` |
| Rule only the provider can apply | not set | `provider_only` | set by the backend |
| Number of newest backup sets to keep | `--keep-newest` | `keep_newest` | `KeepNewest` |

A server sets `provider_only` to `true` on a listed policy whose provider rule has conditions that the other fields do not show, such as a tag filter. It refuses to add a policy with `provider_only` set to `true`, under any ID, as an invalid argument. A client from before this field drops it, so a policy that such a client lists and adds again is stored without the restriction.

`keep_newest` is a number of backup sets, not of objects. A `delete` policy with it set keeps that many of the newest complete sets below its prefix at any age, and it removes older sets only as a whole. [Keep the newest backup sets](../lifecycle/README.md#keep-the-newest-backup-sets) says what a set is, when it is complete and which policies are refused. In a server request:

- `keep_newest` is a whole number from 0 to 2147483647. A negative number, a fraction, a string and `null` are refused as an invalid argument. Zero and a request without the field both mean that the setting is off.
- A listed policy has `keep_newest` only when it is not zero. Adding the listed policy again keeps the setting; adding a policy under the same ID without the field removes it.
- With an S3, GCS or Azure backend, a server refuses a policy with the setting as not implemented by the backend.

`objstore policy add` sets it with `--keep-newest n`, and each client SDK has a field for it. A policy added under the same ID without the count replaces the policy and has no `keep_newest`.

On the `local` backend, `archive` copies the object to the destination, reads the copy back, and then removes the object from the store. A destination that cannot be read back, such as `glacier` or `azurearchive`, gets nothing: the pass leaves the policy out and the objects stay. See [How a pass archives](../lifecycle/README.md#how-a-pass-archives).

`destination_type` is `glacier`, `azurearchive` or `local`. A server refuses `local` unless it runs with `-allow-client-local-archive` (`archive.allow_client_local_destinations`), and then `path` is the only setting a client may send for it.

## CLI

```bash
objstore policy add cleanup-old-logs logs/ 30 delete
objstore policy list
objstore policy apply
objstore policy remove cleanup-old-logs
```

- With the `local` backend, policies are kept in `.lifecycle-policies.json` in the storage path.
- `policy apply` with a cloud backend returns an error: the provider applies the policy.
- Adding an `archive` policy to a local store needs a CLI built with the `glacier` tag and the `archive-vault-name` setting. `policy apply` does not apply that policy: the policy file does not keep the destination, and a copy in Glacier cannot be read back. It applies the other policies and returns an error that names the ones it left out.
- Add `--server` to manage a running server's policies.

## REST

```bash
curl -X POST http://localhost:8080/api/v1/policies \
  -H 'Content-Type: application/json' \
  -d '{"id": "cleanup-logs", "prefix": "logs/", "retention_seconds": 2592000, "action": "delete"}'

# Five days, and always the newest complete backup set
curl -X POST http://localhost:8080/api/v1/policies \
  -H 'Content-Type: application/json' \
  -d '{"id": "expire-backups", "prefix": "backups/db/", "retention_seconds": 432000, "action": "delete", "keep_newest": 1}'

curl http://localhost:8080/api/v1/policies
curl -X POST http://localhost:8080/api/v1/policies/apply
curl -X DELETE http://localhost:8080/api/v1/policies/cleanup-logs
```

With the `local` backend, every server binary keeps lifecycle policies in a file in the storage path by default, so they are still in force after a restart. The file does not keep the destination of an `archive` policy: add such a policy again after a restart, or the server does not apply it. With `lifecycle.manager: memory`, all policies are lost when the server stops.

## Applying on a schedule

**A server binary with the `local` backend applies its policies on a schedule by default.** It deletes and archives expired objects without a request. The policies include those left in the policy file by an earlier run or by the CLI.

| Key | Flag | Default | Meaning |
|---|---|---|---|
| `lifecycle.run` | `-lifecycle-run` | `true` | Run the scheduled pass |
| `lifecycle.interval` | `-lifecycle-interval` | `1h` | Time between passes; the first pass runs one interval after the start |
| `lifecycle.manager` | `-lifecycle-manager` | `persistent` | `persistent` or `memory` |
| `lifecycle.policy_file` | `-lifecycle-policy-file` | not set | Policy file of the persistent manager; not set means `.lifecycle-policies.json` |

To stop the schedule, set `lifecycle.run` to `false`. An apply request still runs a pass.

The section has no effect with another backend. `s3`, `gcs` and `azure` apply their policies themselves, and an apply request to a server with one of them returns an error when there are policies to apply.

The CLI applies policies only when you run `policy apply`. For a server with `lifecycle.run` set to `false`, run it from a scheduler. For a `local` store without a server, replace `--server` with `--backend-path` and the storage path:

```bash
# Daily at 02:00
0 2 * * * /usr/local/bin/objstore policy apply --server http://localhost:8080
```

A pass, scheduled or requested, covers the whole store.

A pass needs the store lock, which orders it against writes from other processes. On a platform without the lock, such as Windows, a pass deletes and archives nothing. See [Several processes on one directory](../lifecycle/README.md#several-processes-on-one-directory).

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

Settings of the `local` backend, for a program that opens the store itself. Their defaults differ from those of the server binaries:

| Setting | Default | Meaning |
|---|---|---|
| `lifecycleManagerType` | `memory` | `memory` or `persistent` |
| `lifecyclePolicyFile` | `.lifecycle-policies.json` | Policy file of the persistent manager; any other name is a file below `.tmp-lifecycle` in the storage directory |
| `runLifecycle` | not set | `true` applies policies on a schedule, with either manager |
| `lifecycleInterval` | `1h` | Time between scheduled passes, a positive Go duration |

### Your own FileSystem

`common.NewPersistentLifecycleManager` keeps the policy file on any `common.FileSystem`. Only the file system of the `local` backend has a lock that two managers share. With another one, such as a `storagefs.StorageFS` over an object store, there is no lock and no write that depends on what is stored. Two managers on one policy file can then disturb each other:

- When two managers change the policies at the same moment, the last save wins. The change of the other manager is lost, and its call has returned no error.
- A save that fails puts the previous policies back only while the file holds what the failed save wrote. When the file holds something else, or is gone, another manager changed it. That change stays, and the error says that the previous policies were not put back. Call `GetPolicies` then to see which policies are in force.
- A moment remains between that look and the write that puts the policies back. A change that another manager saves in this moment is lost. The same holds for a change that gives the same document as the failed save, because nothing tells the two apart.

Use one manager for each policy file there, or make sure that only one of them changes the policies at a time.
