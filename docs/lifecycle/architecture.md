# Lifecycle Management Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

A lifecycle policy deletes or archives objects under a prefix once they pass an age. Usage is in [Lifecycle Policy Configuration](user.md).

## Policy

```go
type LifecyclePolicy struct {
    ID          string
    Prefix      string
    Retention   time.Duration
    Action      string   // "delete" or "archive"
    Destination Archiver // archive only
}
```

`AddPolicy`, `RemovePolicy` and `GetPolicies` are part of `common.Storage`. What `AddPolicy` checks depends on the backend: see [Policy validation](README.md#policy-validation).

## Who enforces a policy

| Backend | Enforcement |
|---|---|
| `local`, `memory` | go-objstore, when policies are applied |
| `s3` | Amazon S3: the policy is written as a bucket lifecycle rule. `archive` moves the object to the Glacier storage class; `Destination` is ignored. |
| `gcs` | Google Cloud Storage: the policy is written as a bucket lifecycle rule, matched by prefix and age. The service does not store the policy ID. |
| `azure` | Azure Storage: the policy is written as a management-policy rule named by its ID. Needs the management client (`subscriptionID`, `resourceGroup`); without it the call fails with `ErrLifecycleNotAvailable`. |
| `glacier`, `azurearchive` | None: archive destinations hold no policies |

Provider rules count in days, with a minimum of one. `s3` and `gcs` round a retention down to whole days.

## Applying policies

For `local` and `memory`, each policy is compared with the objects under its prefix. An object older than `Retention` is deleted, or copied to `Destination`. Archiving copies: the source object stays.

The lock on an object belongs to one `local` backend instance and is not shared between processes. A directory therefore has [one writing process](user.md#one-writing-process-per-directory).

Application happens in three ways:

- An apply request to a server, or `objstore policy apply`. One object's failure does not stop the others.
- The `runLifecycle` setting of the `local` backend: `true` starts an hourly background pass. It needs the in-memory policy manager.
- `Process(storage)` on a `LifecycleManager` that the embedding application creates with `NewLifecycleManager` from `pkg/local` or `pkg/memory`. It applies the policies added to that manager, not those added to the backend, and ignores the errors of single objects. The `local` one also removes expired [multipart uploads](../buckets/README.md).

An apply request examines one listing page, the first 1000 objects of the store across all prefixes. Objects beyond that page are not reached.

## Policy storage

The `local` backend keeps policies in memory by default. `lifecycleManagerType` set to `persistent` stores them in `lifecyclePolicyFile` (`.lifecycle-policies.json`) under the storage path. An archive destination is not stored in the file, so a reloaded archive policy has none and is skipped without an error.

The `objstore` CLI selects the persistent manager. The server binaries do not, so their lifecycle policies are lost at restart.
