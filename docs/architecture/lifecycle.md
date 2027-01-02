# Lifecycle Management Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

A lifecycle policy deletes or archives objects under a prefix once they pass an age. Usage is in [Lifecycle Policy Configuration](../configuration/lifecycle.md).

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

`AddPolicy`, `RemovePolicy` and `GetPolicies` are part of `common.Storage`. An invalid policy is refused with `ErrInvalidPolicy`.

## Who enforces a policy

| Backend | Enforcement |
|---|---|
| `local`, `memory` | go-objstore, when policies are applied |
| `s3` | Amazon S3: the policy is written as a bucket lifecycle rule. `archive` moves the object to the Glacier storage class; `Destination` is ignored. |
| `gcs` | Google Cloud Storage: the policy is written as a bucket lifecycle rule, matched by prefix and age. The service does not store the policy ID. |
| `azure` | Azure Storage: the policy is written as a management-policy rule named by its ID. Needs the management client (`subscriptionID`, `resourceGroup`); without it the call fails with `ErrLifecycleNotAvailable`. |
| `glacier`, `azurearchive` | None: archive destinations hold no policies |

Provider rules work in whole days, with a minimum of one. On `gcs`, a retention that is not a whole number of days is refused while the bucket has a policy rule for the same prefix and the next shorter whole number of days. An earlier version can have written that rule for the same retention, so remove it first. A retention that was rounded up is also refused when the bucket has a rule for the same prefix and age with the other action: remove that policy first, or use whole days.

## Applying policies

For `local` and `memory`, each policy is compared with the objects under its prefix. An object older than `Retention` is deleted, or copied to `Destination`. Archiving copies: the source object stays.

Application happens in three ways:

- An apply request to a server, or `objstore policy apply`. One object's failure does not stop the others.
- The `runLifecycle` setting of the `local` backend: `true` starts an hourly background pass. It needs the in-memory policy manager.
- `Process` on the `local` and `memory` backends, called by the embedding application. It ignores the errors of single objects and also removes expired [multipart uploads](../buckets/README.md).

An apply request examines one listing page, the first 1000 objects of the store across all prefixes. Objects beyond that page are not reached.

## Policy storage

The `local` backend keeps policies in memory by default. `lifecycleManagerType` set to `persistent` stores them in `lifecyclePolicyFile` (`.lifecycle-policies.json`) under the storage path. An archive destination is not stored in the file, so a reloaded archive policy has none. Applying it leaves each object where it is and reports a failed action for it.

The `objstore` CLI selects the persistent manager. The server binaries do not, so their lifecycle policies are lost at restart.
