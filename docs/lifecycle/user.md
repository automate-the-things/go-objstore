# Lifecycle Policy Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Delete or archive old objects by prefix and age. How each backend enforces a policy: [Lifecycle Management Architecture](architecture.md).

## Policy fields

| Field | CLI | REST, gRPC, QUIC, MCP, Unix | Go (`common.LifecyclePolicy`) |
|---|---|---|---|
| Identifier | `<id>` | `id` | `ID` |
| Key prefix | `<prefix>` | `prefix` | `Prefix` |
| Age | `<retention-days>` | `retention_seconds` | `Retention` |
| Action, `delete` or `archive` | `<action>` | `action` | `Action` |
| Archive destination | `archive-vault-name` setting | `destination_type`, `destination_settings` | `Destination` |

`archive` copies the object to the destination and leaves the source in place. `destination_type` is `glacier`, `azurearchive` or `local`. A server refuses `local` unless it runs with `-allow-client-local-archive`.

## CLI

```bash
objstore policy add cleanup-old-logs logs/ 30 delete
objstore policy list
objstore policy apply
objstore policy remove cleanup-old-logs
```

- With the `local` backend, policies are kept in `.lifecycle-policies.json` in the storage path.
- `policy apply` with a cloud backend returns an error: the provider applies the policy.
- A local `archive` policy needs a CLI built with the `glacier` tag and the `archive-vault-name` setting. The destination is not saved with the policy, so a later `policy apply` skips it without an error. Use `objstore archive` instead ([CLI](../cli/cli.md#archive)).
- Add `--server` to manage a running server's policies.
- **To add a policy to a server, also set `--server-protocol grpc` or `quic`.** Over `rest`, the default, the CLI does not send the age. The server stores zero, and the next `policy apply` acts on every object under the prefix ([CLI](../cli/cli.md#policy)).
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

A server binary keeps lifecycle policies in memory. Add them again after a restart.

## One writing process per directory

With the `local` backend, let only one process write to a storage directory, and configure that directory only once in it. The lock that protects an object while a policy acts on it is held inside one backend instance. If another process, or a second backend on the same directory, replaces an object at the moment its policy acts, the new object can be deleted or archived.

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
| `lifecycleManagerType` | `memory` | `memory` or `persistent` |
| `lifecyclePolicyFile` | `.lifecycle-policies.json` | Policy file of the persistent manager |
| `runLifecycle` | not set | `true` applies policies every hour; `memory` manager only |
