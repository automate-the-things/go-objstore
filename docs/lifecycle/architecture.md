# Lifecycle Management Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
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
| `azure` | Azure Storage: the policy is written as a management-policy rule named by its ID. Needs the management client (`subscriptionID`, `resourceGroup`); without it `AddPolicy` and `RemovePolicy` fail with `ErrLifecycleNotAvailable` and `GetPolicies` returns an empty list. |
| `glacier`, `azurearchive` | None: archive destinations hold no policies |

Provider rules count in days, with a minimum of one. `s3` and `gcs` round a retention down to whole days; `azure` sends a fraction of a day, and `GetPolicies` returns whole days.

## Applying policies

For `local` and `memory`, each policy is compared with the objects under its prefix. An object older than `Retention` is deleted, or copied to `Destination`. Archiving copies: the source object stays.

The age counts from the last modification. An apply request takes that time from the object metadata, so changing the metadata of an object starts its age again. On `local`, the background pass and `Process` take it from the data file, which a metadata change does not touch.

No lock covers the step from the age check to the action. An object that is replaced between the two is deleted or copied although it is new. See [One writing process per directory](user.md#one-writing-process-per-directory).

Application happens in three ways:

- An apply request to a server, or `objstore policy apply`. One object's failure does not stop the others: the CLI prints it, the gRPC and QUIC servers log it, and the REST, MCP and Unix servers only leave it out of `objects_processed`.
- The `runLifecycle` setting of the `local` backend: `true` starts a background pass every hour, the first one an hour after the start. It needs the in-memory policy manager; with the persistent one the setting has no effect and gives no error.
- `Process(storage)` on a `LifecycleManager` that the embedding application creates with `NewLifecycleManager` from `pkg/local` or `pkg/memory`. It applies the policies added to that manager, not those added to the backend, and ignores the errors of single objects. The `local` one also removes expired [multipart uploads](../buckets/README.md).

An apply request examines one listing page, the first 1000 objects of the store across all prefixes. Objects beyond that page are not reached. The background pass and `Process` examine every object.

The server binaries run only on `local` or `memory`. A server that your application embeds with a cloud backend also accepts an apply request. On `s3` it deletes the objects that are past the age of a `delete` rule itself, and skips `archive` rules. On `gcs` and `azure` it changes nothing, because their listing has no object age.

> **Warning: on `s3`, leave the enforcement to Amazon S3, and send no apply request when the bucket has a rule whose filter is anything but a plain prefix.** The request can delete objects that the rule never matched.

`GetPolicies` takes only `Filter.Prefix` from a bucket rule. Every other way to select objects is lost, and the policy gets an empty prefix, which matches the whole bucket:

| Selection in the bucket rule | Prefix of the policy |
|---|---|
| `Filter.Prefix` | The same prefix |
| `Filter.Tag` | Empty |
| `Filter.ObjectSizeGreaterThan`, `Filter.ObjectSizeLessThan` | Empty |
| `Filter.And` | Empty, also when the `And` contains a prefix |
| `Prefix` of the rule itself, the older form without a filter | Empty |

So a rule that expires objects with one tag after 30 days becomes a policy that deletes every object older than 30 days on the listing page. go-objstore writes its own rules with `Filter.Prefix` only. Check the rules that others wrote before you allow apply requests, which every server transport accepts.

## Policy storage

The `local` backend keeps policies in memory by default. `lifecycleManagerType` set to `persistent` stores them in `lifecyclePolicyFile` (`.lifecycle-policies.json`) under the storage path. An archive destination is not stored in the file, so a reloaded archive policy has none and is skipped without an error.

The `objstore` CLI selects the persistent manager. The server binaries do not, so their lifecycle policies are lost at restart.
