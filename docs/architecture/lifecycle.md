# Lifecycle Management Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-24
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
    KeepNewest  int      // delete only: backup sets to keep at any age, 0 is off
}
```

`AddPolicy`, `RemovePolicy` and `GetPolicies` are part of `common.Storage`. An invalid policy is refused with `ErrInvalidPolicy`. `local`, `memory`, `azure`, `s3` and `gcs` refuse a policy that was read from a provider rule that holds more than a policy can state, with `ErrProviderOnlyPolicy`.

`KeepNewest` is a number of backup sets, not of objects. The servers take and return it as `keep_newest` on every transport and leave it out of a listing when it is zero; the client SDKs send and read it. The C library has no lifecycle policy call. What a set is, and what the program that writes the sets must do, is in [Keep the newest backup sets](../lifecycle/README.md#keep-the-newest-backup-sets).

## Who enforces a policy

| Backend | Enforcement |
|---|---|
| `local` | go-objstore, on a schedule or when policies are applied. The server binaries run the schedule by default. |
| `memory` | go-objstore, when policies are applied |
| `s3` | Amazon S3: the policy is written as a bucket lifecycle rule. `archive` moves the object to the Glacier storage class; `Destination` is ignored. |
| `gcs` | Google Cloud Storage: the policy is written as a bucket lifecycle rule, matched by prefix and age. The service does not store the policy ID. |
| `azure` | Azure Storage: the policy is written as a management-policy rule named by its ID. Needs the management client (`subscriptionID`, `resourceGroup`); without it `AddPolicy`, `RemovePolicy`, `GetPolicies` and an apply request fail with `ErrLifecycleNotAvailable`. |
| `glacier`, `azurearchive` | None: archive destinations hold no policies |

Provider rules work in whole days, with a minimum of one. They look at one object at a time and cannot count sets, so `s3`, `gcs` and `azure` refuse a policy with `KeepNewest`, with an error that is both `ErrInvalidPolicy` and `ErrNotSupported`.

## Applying policies

For `local` and `memory`, each policy is compared with the objects under its prefix. An object whose last modification is longer ago than `Retention` is deleted or archived.

A policy with `KeepNewest` acts on whole sets. The pass lists the store to the end, selects the sets that expire, and then removes them, the marker `_COMPLETE` first. The newest complete sets stay, and with fewer of them than `KeepNewest` nothing below the prefix expires. Policies without the setting leave the objects of these sets alone.

Archiving on `local` moves the object: the pass copies it to `Destination`, reads the copy back, and removes the source only when the copy is the same. A policy without a destination, or with one that cannot be read back (`glacier`, `azurearchive`), is left out and its objects stay.

The destination must be another store. A pass compares the directories when the destination is a `local` store, also behind the client-side encryption. A `local` store behind another wrapper refuses the copy itself, before it writes, when the wrapper passes on the context or the reader. The pass then leaves the policy out and the source stays. The types `local`, `memory`, `s3`, `gcs` and `azure`, also behind the client-side encryption, are known to be another store. A destination of any other type shows it when the copy arrives in a `local` store of another directory. One that does not show it may hold the copy in the source store itself, under any name, so the source stays, the error says so, and the pass leaves the policy out. A pass removes nothing from a destination, also not such a copy, because another writer may have replaced it.

Every `local` store has an archive ID, and the copy of a key is named `<archive ID>/<key>`. A key whose name another key may share on the destination, for example by case, is copied to `<archive ID>/key-sha256-<digest>/<key>`, where the digest is the SHA-256 of the key. A name that is too long becomes `<archive ID>/long-key-sha256-<digest>`, which does not hold the key. For both names with a digest the pass keeps the key at the destination too: in the metadata entry `archived_key_base64` of the copy, or, when the entry does not fit or the destination keeps no metadata, in the object `<archive ID>/key-sha256-<digest>.key`.

A destination that keeps objects as files cannot hold both `<archive ID>/reports` and `<archive ID>/reports/january`. The copy that comes later, in either order, gets the name with the digest, and the earlier copy stays as it is. No key can meet that name: a key that itself starts with `key-sha256-` or `long-key-sha256-` is always copied under its own digest. When a later pass archives the key again and the copy under the digest already has the same content and metadata, the pass keeps that copy and writes no other. When a key has a copy under both names, the one named `<archive ID>/<key>` is the later one.

To restore from a listing, look at the form of the name first, never at the metadata, because an object can have an entry `archived_key_base64` of its own:

- `<archive ID>/key-sha256-<digest>.key` is no copy. Its content is the key with this digest.
- For `<archive ID>/key-sha256-<digest>/<rest>`, test `<rest>`, then the kept key.
- For `<archive ID>/long-key-sha256-<digest>`, test the kept key.
- For any other `<archive ID>/<rest>`, `<rest>` is the key.

A tested key is the right one only when its SHA-256 is the digest in the name. The steps are in [Find the key of a copy](../lifecycle/README.md#find-the-key-of-a-copy).

Application happens in three ways:

- The scheduled pass of the `local` backend. The `runLifecycle` setting starts it, with the in-memory or the persistent policy manager, and `lifecycleInterval` sets the time between passes, one hour by default. The first pass runs one interval after the start. It also removes expired [multipart uploads](../buckets/README.md). No other backend has a scheduled pass that a setting starts.
- An apply request to a server, or `objstore policy apply`. One object's failure does not stop the others. On a server, a policy the backend cannot apply safely is left out and named in the error: every policy on `s3`, `gcs` and `azure`, and `archive` policies on `memory`.
- `Process` of the in-memory lifecycle manager of the `local` and `memory` backends, called by the embedding application. On `local` it does the same as one scheduled pass. On `memory` it ignores the errors of single objects, and archiving copies: the source object stays.

A pass covers the whole store. An apply request to a server reads the listing page by page to its end; the scheduled pass walks the directory tree.

### Store lock

On `local`, a pass takes the store lock before it removes an object, and checks again that the object is unchanged. No process that uses the lock can replace the object between the check and the removal.

- A pass that cannot get the lock within ten seconds stops, and the remaining objects stay for the next pass.
- On a platform without the lock, such as Windows, a pass deletes and archives nothing. The scheduled pass logs an error; an apply request returns one.

See [Several processes on one directory](../lifecycle/README.md#several-processes-on-one-directory).

## Policy storage

A `local` store that an application opens itself keeps policies in memory by default. `lifecycleManagerType` set to `persistent` stores them in a file: `.lifecycle-policies.json` in the storage path, or, when `lifecyclePolicyFile` gives another name, a file of that name below `.tmp-lifecycle/` in the storage path. An archive destination is not stored in the file, so a reloaded archive policy has none and is not applied until it is added again.

The `objstore` CLI and the server binaries select the persistent manager, so their lifecycle policies survive a restart. A server set to `lifecycle.manager: memory` loses them when it stops. The server settings are in [Applying on a schedule](../configuration/lifecycle.md#applying-on-a-schedule).
