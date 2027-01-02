# Replication and Sync Documentation

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-10-09
> Conflicts with this document are defects. Fix them here first.

Comprehensive guide to replicating and synchronizing data between storage backends in go-objstore.

## Table of Contents

1. [Overview](#overview)
2. [Quick Start](#quick-start)
3. [Replication Modes](#replication-modes)
4. [Encryption Layers](#encryption-layers)
5. [Configuration](#configuration)
6. [API Usage](#api-usage)
7. [Best Practices](#best-practices)
8. [Technical Details](#technical-details)

---

## Overview

The go-objstore replication system provides automated synchronization between storage backends with comprehensive encryption support. Key features include:

- **Multi-backend support**: Replicate between any combination of storage backends (local, S3, GCS, Azure, etc.)
- **Flexible replication modes**: Choose between transparent (re-encryption) or opaque (direct copy) modes
- **Three-layer encryption**: Backend at-rest, source DEK, and destination DEK encryption
- **Change detection**: Efficient metadata-based change detection using ETag and LastModified
- **Background sync**: Automated periodic synchronization with configurable intervals
- **Incremental sync**: JSONL-based change log for efficient incremental updates
- **Real-time sync**: File system watcher for immediate change propagation
- **Full API coverage**: Manage replication via gRPC, REST, QUIC, or CLI

### Use Cases

- **Disaster recovery**: Replicate production data to backup storage
- **Multi-cloud backup**: Copy data across cloud providers for redundancy
- **Data migration**: Move data from one backend to another
- **Geographic distribution**: Sync data to multiple regions
- **Development/staging**: Mirror production data to test environments
- **Compliance**: Maintain encrypted copies in different jurisdictions

---

## Quick Start

### Basic Replication Setup

Create a simple replication policy that copies local files to S3:

```bash
# Using CLI
objstore replication add \
  --id=local-to-s3 \
  --source-backend=local \
  --source-setting=path=/data/production \
  --dest-backend=s3 \
  --dest-setting=bucket=backup-bucket \
  --dest-setting=region=us-east-1 \
  --interval=5m \
  --mode=transparent

# List policies
objstore replication list

# Trigger manual sync
objstore replication sync --id=local-to-s3

# Sync all policies
objstore replication sync --all
```

### Programmatic Usage

```go
package main

import (
    "context"
    "time"

    "github.com/jeremyhahn/go-objstore/pkg/common"
    "github.com/jeremyhahn/go-objstore/pkg/replication"
    "github.com/jeremyhahn/go-objstore/pkg/adapters"
    "github.com/jeremyhahn/go-objstore/pkg/audit"
)

func main() {
    // Create replication manager
    logger := adapters.NewStdoutLogger()
    auditLog := audit.NewJSONAuditLogger("audit.log")

    manager, err := replication.NewPersistentReplicationManager(
        &replication.OSFileSystem{},
        "policies.json",
        5*time.Minute,
        logger,
        auditLog,
    )
    if err != nil {
        panic(err)
    }

    // Define replication policy
    policy := common.ReplicationPolicy{
        ID:                  "local-to-s3",
        SourceBackend:       "local",
        SourceSettings:      map[string]string{"path": "/data/production"},
        DestinationBackend:  "s3",
        DestinationSettings: map[string]string{
            "bucket": "backup-bucket",
            "region": "us-east-1",
        },
        CheckInterval:   5 * time.Minute,
        Enabled:         true,
        ReplicationMode: common.ReplicationModeTransparent,
    }

    // Add policy
    err = manager.AddPolicy(policy)
    if err != nil {
        panic(err)
    }

    // Start background sync
    ctx := context.Background()
    go manager.Run(ctx)

    // Trigger manual sync
    result, err := manager.SyncPolicy(ctx, "local-to-s3")
    if err != nil {
        panic(err)
    }

    fmt.Printf("Synced %d objects in %s\n", result.Synced, result.Duration)
}
```

---

## Replication Modes

### Transparent Mode

In transparent mode, data is decrypted from the source and re-encrypted for the destination. This allows for different encryption keys at each end.

**Use when:**
- Source and destination use different encryption keys
- You need to process or transform data during replication
- Migrating between backends with different encryption requirements

**Example:**
```go
policy := common.ReplicationPolicy{
    ID:              "encrypted-migration",
    SourceBackend:   "local",
    DestinationBackend: "s3",
    ReplicationMode: common.ReplicationModeTransparent,
    Encryption: &common.EncryptionPolicy{
        Source: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "source-key-id",
        },
        Destination: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "dest-key-id",
        },
    },
}
```

### Opaque Mode

In opaque mode, encrypted blobs are copied directly without decryption/re-encryption. Backend at-rest encryption still applies, but client-side encryption is bypassed, so an opaque policy that enables source or destination encryption is refused.

**Use when:**
- Source and destination use the same encryption keys
- Maximum performance is required
- Creating encrypted backups
- Archiving encrypted data

**Example:**
```go
policy := common.ReplicationPolicy{
    ID:              "encrypted-backup",
    SourceBackend:   "local",
    DestinationBackend: "local",
    ReplicationMode: common.ReplicationModeOpaque,
    Encryption: &common.EncryptionPolicy{
        Backend: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "backend-key",
        },
    },
}
```

---

## Encryption Layers

The replication system supports three independent encryption layers. A policy never replicates without the encryption it enables:

- Register an encrypter factory for each enabled layer after you add the policy. The factory must resolve the `default_key` of that layer, which is the key the sync encrypts with. A layer without a `default_key` uses the default key that the factory has when the sync starts, for the whole sync. When `DefaultKeyID` of the factory is empty, the sync takes the key ID that the default encrypter reports, if the factory resolves that ID. Without such an ID, a destination layer and a backend layer with a local destination are refused with an error that asks for a `default_key`. A layer that is only read needs no key ID.
- A sync whose policy enables a layer without a usable key is refused before it reads or writes an object. The error names the policy and the layer.
- `AddPolicy` refuses a layer that a sync would not encrypt: the provider `noop`, source or destination encryption in opaque mode, backend encryption without a local backend, and a key that an already registered factory cannot resolve.

A server started from the command line registers no factory. Encryption that a client enables with `--backend-key`, `--source-dek` or `--dest-dek` works only on a server whose application registers the factories.

### Layer 1: Backend At-Rest Encryption

Storage-layer encryption provided by the backend itself.

- **Cloud backends**: S3 SSE/KMS, GCS CMEK, Azure SSE (configured via backend settings)
- **Local backend**: Configurable via `encryption.backend` in replication policy
- **Default**: No encryption (noop)

**Example (S3 with KMS):**
```go
DestinationSettings: map[string]string{
    "bucket":     "encrypted-bucket",
    "region":     "us-east-1",
    "kms_key_id": "arn:aws:kms:us-east-1:123456789:key/my-key",
}
```

### Layer 2: Source DEK (Data Encryption Key)

Application-layer encryption applied before reading from source.

- Configured via `encryption.source` in replication policy
- Decrypts data after download from source storage
- Only used in transparent mode
- Default: No encryption (noop)

### Layer 3: Destination DEK

Application-layer encryption applied before writing to destination.

- Configured via `encryption.destination` in replication policy
- Encrypts data before upload to destination storage
- Only used in transparent mode
- Default: No encryption (noop)

### Encryption Flow Diagram

```
┌─────────────────────────────────────────────────────────────┐
│ Layer 3: Client-Side Destination DEK (Application)         │
│ - Configurable via encryption.destination                   │
│ - Encrypts before upload to destination                     │
│ - Default: noop                                              │
└─────────────────────────────────────────────────────────────┘
                            ↓
┌─────────────────────────────────────────────────────────────┐
│ Layer 2: Client-Side Source DEK (Application)              │
│ - Configurable via encryption.source                        │
│ - Decrypts after download from source                       │
│ - Default: noop                                              │
└─────────────────────────────────────────────────────────────┘
                            ↓
┌─────────────────────────────────────────────────────────────┐
│ Layer 1: Backend At-Rest Encryption (Storage)              │
│ - Cloud: S3 SSE/KMS, GCS CMEK, Azure SSE                   │
│ - Local: Configurable via encryption.backend                │
│ - Default: noop                                              │
└─────────────────────────────────────────────────────────────┘
```

### Complete Encryption Example

```go
policy := common.ReplicationPolicy{
    ID:              "triple-encrypted-backup",
    SourceBackend:   "local",
    SourceSettings:  map[string]string{"path": "/secure/data"},
    DestinationBackend: "s3",
    DestinationSettings: map[string]string{
        "bucket":     "encrypted-backup",
        "region":     "us-east-1",
        "kms_key_id": "arn:aws:kms:us-east-1:123:key/s3-key",
    },
    ReplicationMode: common.ReplicationModeTransparent,
    Encryption: &common.EncryptionPolicy{
        Backend: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "local-disk-key",
        },
        Source: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "app-source-dek",
        },
        Destination: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "app-dest-dek",
        },
    },
}

// Set encryption factories
backendFactory := createCustomFactory("local-disk-key")
sourceFactory := createCustomFactory("app-source-dek")
destFactory := createCustomFactory("app-dest-dek")

manager.SetBackendEncrypterFactory("triple-encrypted-backup", backendFactory)
manager.SetSourceEncrypterFactory("triple-encrypted-backup", sourceFactory)
manager.SetDestinationEncrypterFactory("triple-encrypted-backup", destFactory)
```

---

## Configuration

### Policy Configuration Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string | Yes | Unique identifier for the policy |
| `source_backend` | string | Yes | Source backend type (local, s3, gcs, azure) |
| `source_settings` | map[string]string | Yes | Backend-specific configuration |
| `source_prefix` | string | No | Filter objects by key prefix |
| `destination_backend` | string | Yes | Destination backend type |
| `destination_settings` | map[string]string | Yes | Backend-specific configuration |
| `check_interval` | duration | Yes | How often to check for changes |
| `enabled` | bool | Yes | Whether policy is active |
| `replication_mode` | string | Yes | "transparent" or "opaque" |
| `encryption` | object | No | Encryption configuration |

### Backend Settings Examples

**Local Backend:**
```go
Settings: map[string]string{
    "path": "/data/storage",
}
```

**S3 Backend:**
```go
Settings: map[string]string{
    "bucket":    "my-bucket",
    "region":    "us-east-1",
    "endpoint":  "https://s3.amazonaws.com",  // Optional
    "kms_key_id": "arn:aws:kms:...",          // Optional (SSE-KMS)
}
```

**S3-Compatible Endpoint (s3 backend with `endpoint`):**
```go
Settings: map[string]string{
    "bucket":         "my-bucket",
    "endpoint":       "http://localhost:4566",
    "forcePathStyle": "true",
    "region":         "us-east-1",
}
```

Settings maps never carry credentials: `AddPolicy` refuses a policy whose source
or destination settings hold a key such as `accessKey` or `accountKey`, with
`*common.CredentialSettingError`, so no secret is written to the policy file.
A policy is persisted and re-synced on a schedule, so it never holds a
`common.Credentials` handle either. The embedding application supplies a
`replication.CredentialProvider` when it constructs the manager, and each sync
asks it for one handle per target:

```go
type CredentialProvider interface {
    Credentials(ctx context.Context, target CredentialTarget) (common.Credentials, error)
}

mgr, err := replication.NewPersistentReplicationManager(
    fs, policyFile, interval, logger, auditLog,
    replication.WithCredentialProvider(provider),
)
```

`CredentialTarget` names the policy ID and the side (`replication.SourceSide`
or `replication.DestinationSide`). The manager passes the returned handle to
the backend's `Configure` and destroys it as soon as that backend is
configured, so the provider returns a fresh handle on every call. The provider
is never persisted, and no handle or credential is stored in a policy, the
policy file, metadata, logs or errors. If the provider fails, that sync fails
with `*replication.CredentialProviderError`, which names the policy and side
but not the provider's own error text (it stays reachable through `Unwrap`).
`objstore.ReplicationConfig.CredentialProvider` passes the same provider
through `EnableReplication`.

Without a provider (nil) replication backends authenticate through the vendor
SDK's default credential chain (environment, shared config, instance or
workload identity); for the S3-compatible example above set `AWS_ACCESS_KEY_ID`
and `AWS_SECRET_ACCESS_KEY` in the environment. The server archive endpoints
and the C library take a credential through the handle as well; see
[Protected Memory](../architecture/protected-memory.md).

**GCS Backend:**
```go
Settings: map[string]string{
    "bucket": "my-gcs-bucket",
    "project": "my-project-id",  // Optional
}
```

**Azure Blob Backend:**
```go
Settings: map[string]string{
    "accountName":   "mystorageaccount",
    "containerName": "mycontainer",
}
```

The Azure account key is a credential and cannot be set in the map. A
replication policy cannot supply it through a handle (see above), so an Azure
replication endpoint that needs an account key is not supported by persisted
policies.

### YAML Configuration File

```yaml
replication:
  - id: local-to-s3-backup
    source:
      backend: local
      settings:
        path: /data/production
      prefix: important/
    destination:
      backend: s3
      settings:
        bucket: production-backup
        region: us-west-2
        kms_key_id: arn:aws:kms:us-west-2:123456789:key/backup-key
    replication_mode: transparent
    check_interval: 5m
    enabled: true
    encryption:
      backend:
        enabled: true
        provider: custom
        default_key: local-encryption-key
      source:
        enabled: true
        provider: custom
        default_key: app-source-key
      destination:
        enabled: true
        provider: custom
        default_key: app-dest-key

  - id: s3-to-gcs-mirror
    source:
      backend: s3
      settings:
        bucket: primary-bucket
        region: us-east-1
    destination:
      backend: gcs
      settings:
        bucket: mirror-bucket
    replication_mode: transparent
    check_interval: 10m
    enabled: true
```

---

## API Usage

### gRPC API

```go
import (
    "context"

    "google.golang.org/grpc"
    objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
)

func main() {
    // Connect to server
    conn, err := grpc.Dial("localhost:50051", grpc.WithInsecure())
    if err != nil {
        panic(err)
    }
    defer conn.Close()

    client := objstorepb.NewObjectStoreClient(conn)
    ctx := context.Background()

    // Create policy
    policy := &objstorepb.ReplicationPolicy{
        Id:                  "my-policy",
        SourceBackend:       "local",
        SourceSettings:      map[string]string{"path": "/data"},
        DestinationBackend:  "s3",
        DestinationSettings: map[string]string{"bucket": "backup"},
        CheckIntervalSeconds: 300,
        Enabled:             true,
        ReplicationMode:     objstorepb.ReplicationMode_TRANSPARENT,
    }

    // Add policy
    addResp, err := client.AddReplicationPolicy(ctx, &objstorepb.AddReplicationPolicyRequest{
        Policy: policy,
    })
    if err != nil {
        panic(err)
    }
    fmt.Println(addResp.Message)

    // List policies
    listResp, err := client.GetReplicationPolicies(ctx, &objstorepb.GetReplicationPoliciesRequest{})
    if err != nil {
        panic(err)
    }
    for _, p := range listResp.Policies {
        fmt.Printf("Policy: %s (%s -> %s)\n", p.Id, p.SourceBackend, p.DestinationBackend)
    }

    // Trigger sync
    syncResp, err := client.TriggerReplication(ctx, &objstorepb.TriggerReplicationRequest{
        PolicyId: "my-policy",
    })
    if err != nil {
        panic(err)
    }
    fmt.Printf("Synced %d objects\n", syncResp.Result.Synced)

    // Remove policy
    _, err = client.RemoveReplicationPolicy(ctx, &objstorepb.RemoveReplicationPolicyRequest{
        Id: "my-policy",
    })
    if err != nil {
        panic(err)
    }
}
```

### REST API

```bash
# Add replication policy
curl -X POST http://localhost:8080/replication/policies \
  -H "Content-Type: application/json" \
  -d '{
    "id": "my-policy",
    "source_backend": "local",
    "source_settings": {"path": "/data"},
    "destination_backend": "s3",
    "destination_settings": {"bucket": "backup", "region": "us-east-1"},
    "check_interval": 300000000000,
    "enabled": true,
    "replication_mode": "transparent"
  }'

# List policies
curl http://localhost:8080/replication/policies

# Get specific policy
curl http://localhost:8080/replication/policies/my-policy

# Trigger sync for specific policy
curl -X POST http://localhost:8080/replication/trigger?policy_id=my-policy

# Trigger sync for all policies
curl -X POST http://localhost:8080/replication/trigger

# Remove policy
curl -X DELETE http://localhost:8080/replication/policies/my-policy
```

### CLI Commands

```bash
# Add replication policy
objstore replication add \
  --id=backup-policy \
  --source-backend=local \
  --source-setting=path=/data/production \
  --dest-backend=s3 \
  --dest-setting=bucket=production-backup \
  --dest-setting=region=us-east-1 \
  --prefix=critical/ \
  --interval=5m \
  --mode=transparent \
  --source-dek=source-encryption-key \
  --dest-dek=dest-encryption-key

# List all policies
objstore replication list

# Get specific policy
objstore replication get --id=backup-policy

# Sync specific policy
objstore replication sync --id=backup-policy

# Sync all enabled policies
objstore replication sync --all

# Remove policy
objstore replication remove --id=backup-policy
```

---

## Best Practices

### Performance Optimization

1. **Use Opaque Mode for Same-Key Scenarios**
   ```go
   // When source and destination use same encryption
   ReplicationMode: common.ReplicationModeOpaque
   ```

2. **Set Appropriate Check Intervals**
   ```go
   // Frequent changes: shorter interval
   CheckInterval: 1 * time.Minute

   // Infrequent changes: longer interval
   CheckInterval: 30 * time.Minute
   ```

3. **Use Prefix Filtering**
   ```go
   // Only replicate specific prefixes
   SourcePrefix: "important-data/"
   ```

4. **Enable Incremental Sync (Phase 2)**
   - Use change log for large datasets
   - Reduces metadata scanning overhead
   - A damaged line in the change log stops the incremental sync with an error that names the file and the line number, and the log is neither rewritten nor rotated. Repair or remove the line to go on; new changes are still recorded
   - A change has the operation `put` or `delete`. `RecordChange` refuses any other one, and a line with another one counts as damaged. When a `ChangeLog` of your own hands out such a change, it counts as failed, the errors of the sync result name it, and it stays pending
   - A key in the change log is valid UTF-8. `RecordChange` refuses any other one, because JSON has no form for it. A line whose key has an escape for one half of a surrogate pair, such as `\ud83d` alone, counts as damaged, because it stands for no key. A key with the replacement character U+FFFD is a key like any other
   - A last line that a crash cut off does not stop the sync. It is logged as a warning, and the next recorded change moves it to `<log>.partial`. The line leaves the log only after that file and its name in the directory are on disk. When that fails, the log keeps the line and the change is not recorded. Windows cannot sync a directory, so there only the content of the file is synced, and the file system decides when the name is on disk
   - An event has at most 4 MiB in the change log, and a longer one is refused when it is recorded. The policies that process it have another 4 MiB in its line, whatever the size of the event, so every event that is accepted can be acknowledged. Policies whose ids need more than that together are refused by `SetPolicies` and at the start of a sync. When a line runs out of space, the marks of policies that are no longer named are taken out of it. A line over 8 MiB, which a log without its newlines has, is reported as damaged and is not read into memory. When it is the last line and has no newline, the next recorded change moves it to `<log>.partial` with a warning. It can hold changes that are not replicated yet, so look at that file and record them again
   - Writers take turns through a lock on `<log>.lock`, so several processes on one host can share a change log. The file stays beside the log and must not be removed while a process uses the log
   - Syncs of one policy take turns as well, so several processes can run `SyncIncremental` for the same policy on one change log. A sync holds a lock from the moment it reads the log until it has acknowledged its last change. Without that, it could apply an old delete after another sync has applied and acknowledged the later put. The lock is on a file beside the log, `<log>.sync` with six characters that are made from the id of the policy, and that file must not be removed either. A sync that waits for its turn returns the error of its context when the context ends first, and has then applied nothing. Writers and the syncs of other policies do not wait for it
   - A sync also takes the lock of the writers for a moment, to read the log and to mark each change. These waits end with the context of the sync too, also while another process holds the lock. When it ends before the log is read, `SyncIncremental` returns the error of the context. When it ends later, a change that was applied and could not be marked is named in the errors of the result and stays pending, and the next sync applies it again
   - These locks belong to `JSONLChangeLog`. With a `ChangeLog` of your own, also one that wraps a `JSONLChangeLog`, run only one `SyncIncremental` of a policy at a time. `SyncAll` and `SyncAllParallel` take no lock, so do not run them for a policy while another sync of that policy runs
   - Where that lock cannot be taken, `NewJSONLChangeLog` returns an error, because two processes could then lose each other's changes. The error is `errors.ErrUnsupported` when the platform or the file system has no file locks. If only one process uses the log, open it with `NewSingleProcessJSONLChangeLog`: it goes on without the file lock, and the change logs inside that process still take turns
   - `SyncIncremental` applies only the puts and deletes under the `SourcePrefix` of its policy, so policies with different prefixes can share one change log. It compares a key with the prefix as `SyncAll` does. A change outside the prefix is marked as processed for this policy, so it does not hold up the rotation, and the counters of the sync result leave it out. When the prefix of a policy changes, end its syncs, call `SetPolicies` without its id and begin it again like a new policy (see below), because the changes outside the old prefix are already marked. With a `local` source, a change whose key that backend refuses, such as `/reports/x` or `../x`, names no object. It counts as failed, the errors of the sync result name it, and it stays pending until `MarkProcessed` is called for its key
   - v0.9.2-alpha and earlier recorded a key of a `local` source as the caller spelled it, so a pending change can name `alias/x` where `alias` is a link to the directory `reports`. `SyncIncremental` follows the links in the store, applies a put of `alias/x` to `reports/x` and compares that name with the `SourcePrefix`. So keep the links of the store as they are until the first sync after the upgrade has applied the pending changes. A delete is different, because `alias` can have led to another directory when the object was deleted, and the record does not say so. `SyncIncremental` applies a delete of `alias/x` only when the destination has an object `alias/x` and none with the name `reports/x`, and the source does not have `reports/x`, unless a later put of `alias/x` is in the log. It then removes `alias/x` at the destination, or nothing when the `SourcePrefix` covers only `reports/x`. A delete whose two names are both outside the `SourcePrefix` is marked as processed like any other change outside it
   - Any other old change through a link counts as failed, the errors of the sync result name its key and the reason, and it stays pending. No object is removed for it. These are the cases:
     - The link leads out of the store, or the links go in a circle
     - A delete, and the source has `reports/x`, and no later put of `alias/x` is in the log
     - A delete, and the destination has a copy only under the name `reports/x`. It can be the copy of another object
     - A delete, and the destination has a copy under both names
     - A delete, and the destination has a copy under neither name. The copy can be under the name of the directory that the link led to before. This is also so when an earlier sync removed `alias/x` and could not mark the change as processed
     - A delete, and the source or the destination cannot be read, or the destination cannot be listed. Repair the access and run the sync again. It applies the delete, or its error gives one of the reasons above
     - A put or a delete of `alias/x` after one that stays pending. The put is applied, so the destination has `reports/x` from the source, but it stays pending with the earlier change, and each sync applies it again. It does not tell which object the delete was about

     For such a change, look which object it was about, for example in the logs of the program that made it. When it was deleted and the source does not have it now, remove its copy: for a name that the source can list, such as `reports/x` or `archive/x`, record a delete for that name by the rule for missed changes below. A copy with the name `alias/x` is one that an earlier release made. Remove it at the destination itself, by the same rule, because a new record for `alias/x` would go through the link again. When the change was a put, record a put for the name that the source lists. Then call `MarkProcessed` with `alias/x` and the id of the policy, which marks all changes with that key that are in the log, and run the sync again
   - The sync acknowledges the changes that it has read and applied. A change of the same key that is recorded in the meantime, also by another process, stays pending for the next sync. An acknowledgement succeeds only when the directory of the log is on disk after each file that it replaces, and a sync does not start while the directory cannot be synced (on Windows the file system decides when the names are on disk). When a change was applied but could not be acknowledged, the errors of the sync result name it. The next sync applies it again, and a delete of an object that is already gone counts as applied, unless the log was rotated in the meantime: then the change is in the backup and is not applied again. When the sync of the directory failed, the change can be marked already, and the next sync then does not apply it again. Each recorded change gets an `id` of its own in the log, so this also holds when `Rotate` is called during a sync and a change with the same fields takes the old line. A log without the ids stays readable
   - `SetPolicies` names the policies that need the change log, and each call replaces the names from the call before. After such a call a full log moves to a backup when all of them have processed it. Without a call nobody knows which policies still need the changes, so a full log moves to a segment instead, which stays a part of the log (see below). So call it when the program starts, before the first sync, and after each change of the policies, always with the ids of all policies that use the log, also those of other processes. Begin a policy that is new with the steps below:
     ```go
     err := changeLog.SetPolicies([]string{"to-site-b", "to-site-c"})
     ```
   - A policy that is added to the list begins after the changes that the log holds at that moment. They are marked as processed by it, so an old delete never removes an object that only its destination has. A policy that is in the list already keeps its pending changes. When there is no `<log>.policy` yet, or a damaged one, nobody knows which policies are new, and all policies of that call keep the changes that they have not processed. So name only the policies that use the log already in such a call, or none with an empty list, and add a new one with a second call
   - Without `SetPolicies`, also after an upgrade, the active log stays bounded and no policy loses a change. When a change is recorded or acknowledged in a full log, the log moves to a segment beside it: `<log>.seg000001`, then `<log>.seg000002` and so on. The segments still belong to the log. `SyncIncremental` and `GetUnprocessed` find the pending changes in them, the oldest first, and an acknowledgement rewrites only the files that have the change or an earlier one of the same key. So a policy that lags and a program that starts again miss nothing. Do not remove or rename a segment
   - The segments take disk space until `SetPolicies` names a policy. The call moves a segment to a backup when the named policies have processed it and all older ones, and the others follow with the acknowledgements. While a segment is left, the active log waits for it and can grow beyond the maximum size. A damaged line in a segment is reported like one in the active log, with the name of the segment. The oldest segments move first, so the first number can be any. When a segment is missing between two others, the change log is damaged: syncs, acknowledgements and `Rotate` return an error with the name of the missing file, and nothing is applied or moved to a backup. Changes are still recorded. Put the file back from a copy, and the next sync goes on where the last one ended. Without a copy, create an empty file with that name and do step 3 of the procedure for missed changes below, before the next sync: it records what the source has now after the changes that are left
   - Backups that an earlier version made, `<log>.<time>`, are not read again
   - The names are in the file `<log>.policy`, as a JSON array. `SyncIncremental` adds its policy when the file exists and lacks it. The policy then begins after the changes that the log holds, and a warning says that it needs a full sync. `GetUnprocessed` and `MarkProcessed` add nothing, so a look at the pending changes never holds up the rotation. When the file is damaged, no sync starts and the log is not rotated, and the error names the file. Call `SetPolicies` with the policies that were in it to replace it; new changes are still recorded
   - To retire a policy, end its syncs and call `SetPolicies` without its id. After the last policy is retired, a full log moves to a segment as without `SetPolicies`, so the active log stays bounded while changes are still recorded. The segments stay until a policy is added, which begins after the changes in them. When no policy will use the log again, end the recording of changes too
   - A new policy finds only the changes that are recorded after it was named, so it needs a full sync, and it has to be named before that sync begins. Otherwise it misses a change that is recorded during the full sync. Each writer has to record a change after it has written or deleted the object, and to handle a change that it could not record (see below). Begin a new policy in this order:
     1. Stop the writes to the source and wait until those in progress are recorded. When the file `<log>.policy` does not exist, call `SetPolicies` with the ids of the policies that use the log already, or with an empty list when there are none. Then call `SetPolicies` with the ids of all policies and the new one. Go on only when each call returns no error, and allow the writes again
     2. Run `SyncAll` or `SyncAllParallel`, and repeat it until it returns no error and reports no failed object. When the destination has objects under the `SourcePrefix` before this step, for example because the policy ran before, a full sync can leave an old one in place. Then do step 3 of the next procedure instead. It records a delete only for a key that this policy is known to have replicated, so an object that something else put there stays
     3. Run `SyncIncremental` to apply the changes that were recorded since step 1. A change that fails stays pending for the next run. From then on `SyncIncremental` is enough for every change that is recorded
   - `SyncIncremental` sees only the changes that are in the log. The local backend changes the object first and records the change after that. A put, a delete or a completed multipart upload whose change cannot be recorded returns an error that wraps the one of `RecordChange`, although the object is already stored or deleted. So do not take the error for a write that changed nothing. Run the put or the completion again when the change log works: it stores the object once more and records the change. A second delete does not help, because it returns `ErrKeyNotFound` and records nothing. For a delete, and for a put that you cannot run again, record the missed change with the steps below. They record deletes, and `SyncIncremental` applies a delete to whatever object has the key at the destination, also to one that replication never wrote. A shared log gives the delete to every policy whose `SourcePrefix` covers the key. So record a delete for a key only when one of these two holds for each policy that covers it:
     - Only this policy writes under its `SourcePrefix` at its destination, and nothing was there before the policy began. With an empty `SourcePrefix` this means the whole destination. A second policy, another source or a program that writes there rules this out
     - You keep a list of the keys that the policy has replicated, the key is in it, and nothing else has written the object at the destination since. A list of the keys at the destination is no such record, because it does not say who wrote them

     For any other key that the source does not have, record nothing and leave the object at the destination. When a put of that key is still pending, call `MarkProcessed` with the key and the id of the policy, because the put of a missing object fails in every sync. The steps:
     1. Keep the key of each put, completion and delete that returns an error. The object can be stored or deleted all the same. The change log that you give to `SetChangeLog` can also keep the key when its `RecordChange` fails
     2. When that happens, or a program ended during a write, stop the writes to the keys concerned. Record a put for each key that the source has now. Record a delete for each one that it does not have and that the rule above allows. The next `SyncIncremental` applies them
     3. When the keys are not known, stop all writes to the source. List the keys under the `SourcePrefix` at the source and at the destination with `ListWithOptions`, all pages of them. Call `RecordChange` with a `put` for each key at the source. Then take the keys that the source does not have but the destination or a pending change from `GetUnprocessed` has, and call it with a `delete` for each one that the rule above allows. With a `local` source, compare the key of a pending change under the name that the source lists: the backend records a key as it was spelled, such as `./reports/x`, and lists `reports/x`, and the sync applies the change to `reports/x`. So check the key with `common.ValidateKey`, take `strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(key)), "/")` as its name, with the directory that a link leads to in place of the link, and use that name for the comparison and for the delete. A key that `ValidateKey` refuses names no object: record no delete for it and call `MarkProcessed` with it. Handle the others as the rule says. Run `SyncIncremental` until it returns no error and its result has no failed change and no errors, and then allow writes again. When several policies use the log, do this for the prefix and the destination of each of them. `SyncAll` is not enough here: it skips an object whose ETag and size are the same and whose time at the source is not newer. The ETag of the local backend is made from the size and the time in whole seconds, so an object that was replaced by one of the same size can look the same as its old copy
     4. Repeat step 3 at regular intervals, with the same rule for the deletes, when the destination must not keep an object that was deleted at the source
   - The maximum size of the change log is where the rotation becomes due, not a hard limit. While no policy is named, a full log moves to a segment at the next change or acknowledgement. After `SetPolicies` has named one, the log moves to a backup when an acknowledgement leaves no change in it pending for any policy that was named. Until then it grows beyond the maximum size, so it also grows while a policy fails or does not run
   - `Rotate` moves the whole log to a backup at once, and each segment to one of its own, with the changes that are still pending. No sync looks for changes in a backup, and a change that is recorded between the last sync and `Rotate` would move there too. Rotate by hand in this order:
     1. Stop all writes to the source, in every process that records changes in the log, and wait until the writes in progress have ended and are recorded
     2. Run `SyncIncremental` for every policy that uses the log until `GetUnprocessed` returns no error and no change for each of them. While one still has a change, do not rotate
     3. Call `Rotate`
     4. Allow writes again
   - The path of the change log is resolved once, when the log is opened, with the symbolic links in it. The log, its segments and backups, `<log>.lock`, `<log>.policy`, `<log>.partial` and the lock files of the syncs stay there when the process changes its working directory or a link in the path changes

### Security Best Practices

1. **Always Use Encryption for Sensitive Data**
   ```go
   Encryption: &common.EncryptionPolicy{
       Source: &common.EncryptionConfig{Enabled: true},
       Destination: &common.EncryptionConfig{Enabled: true},
   }
   ```

2. **Rotate Encryption Keys Regularly**
   ```go
   // Update encryption keys periodically
   manager.SetSourceEncrypterFactory(policyID, newFactory)
   ```

3. **Use Different Keys for Different Environments**
   ```go
   // Production
   SourceKey: "prod-encryption-key"

   // Staging
   DestinationKey: "staging-encryption-key"
   ```

4. **Enable Backend Encryption for Cloud Storage**
   ```go
   DestinationSettings: map[string]string{
       "kms_key_id": "arn:aws:kms:...",  // S3 SSE-KMS
   }
   ```

### Reliability Best Practices

1. **Monitor Sync Results**
   ```go
   result, err := manager.SyncPolicy(ctx, policyID)
   if result.Failed > 0 {
       // Alert on failures
       alertOps(result.Errors)
   }
   ```

2. **Use Appropriate Timeouts**
   ```go
   ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
   defer cancel()
   ```

3. **Test Disaster Recovery**
   ```bash
   # Regularly verify backup integrity
   objstore replication sync --id=dr-policy
   objstore get --backend=backup test-restore-file
   ```

4. **Enable Audit Logging**
   ```go
   auditLog := audit.NewJSONAuditLogger("replication-audit.log")
   ```

### Cost Optimization

1. **Minimize Cross-Region Transfers**
   - Use same-region replication when possible
   - Consider data transfer costs

2. **Use Lifecycle Policies**
   ```go
   // Archive old backups to cheaper storage
   lifecycle.AddPolicy(common.LifecyclePolicy{
       Prefix:      "backups/",
       Action:      "archive",
       Retention:   90 * 24 * time.Hour,
       Destination: glacierBackend,
   })
   ```

3. **Schedule Sync During Off-Peak Hours**
   ```go
   // Lower bandwidth costs during off-peak
   CheckInterval: 6 * time.Hour  // Sync 4x daily
   ```

---

## Technical Details

For detailed technical information about the replication implementation, architecture, and development roadmap, see:

- [File System Watcher Guide](watchers.md) - Real-time change detection

### Key Components

- **ReplicationManager**: Manages policies and orchestrates sync operations
- **ChangeDetector**: Detects changes using metadata comparison
- **Syncer**: Executes object synchronization with encryption support
- **ChangeLog**: Tracks changes for incremental sync (Phase 2)
- **EncrypterFactory**: Provides encryption/decryption capabilities

### Supported Backends

All storage backends support replication:
- Local filesystem
- Amazon S3
- Google Cloud Storage (GCS)
- Azure Blob Storage
- S3-compatible services (the s3 backend with its `endpoint` option)

---

## Examples

### Example 1: Simple Local to S3 Backup

```go
policy := common.ReplicationPolicy{
    ID:                  "daily-backup",
    SourceBackend:       "local",
    SourceSettings:      map[string]string{"path": "/var/app/data"},
    DestinationBackend:  "s3",
    DestinationSettings: map[string]string{
        "bucket": "app-backups",
        "region": "us-east-1",
    },
    CheckInterval:   24 * time.Hour,
    Enabled:         true,
    ReplicationMode: common.ReplicationModeTransparent,
}
```

### Example 2: Multi-Cloud with Encryption

```go
policy := common.ReplicationPolicy{
    ID:             "s3-to-gcs-encrypted",
    SourceBackend:  "s3",
    SourceSettings: map[string]string{
        "bucket": "aws-primary",
        "region": "us-east-1",
    },
    DestinationBackend: "gcs",
    DestinationSettings: map[string]string{
        "bucket": "gcp-backup",
    },
    CheckInterval:   1 * time.Hour,
    Enabled:         true,
    ReplicationMode: common.ReplicationModeTransparent,
    Encryption: &common.EncryptionPolicy{
        Source: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "aws-app-key",
        },
        Destination: &common.EncryptionConfig{
            Enabled:    true,
            Provider:   "custom",
            DefaultKey: "gcp-app-key",
        },
    },
}
```

### Example 3: Disaster Recovery with Prefix Filter

```go
policy := common.ReplicationPolicy{
    ID:                  "dr-critical-data",
    SourceBackend:       "s3",
    SourceSettings:      map[string]string{
        "bucket": "production-data",
        "region": "us-east-1",
    },
    SourcePrefix:        "critical/",  // Only replicate critical data
    DestinationBackend:  "s3",
    DestinationSettings: map[string]string{
        "bucket": "dr-backup",
        "region": "us-west-2",
    },
    CheckInterval:   5 * time.Minute,  // Frequent sync for DR
    Enabled:         true,
    ReplicationMode: common.ReplicationModeOpaque,  // Same keys, use opaque
}
```

---

## Troubleshooting

### Common Issues

**Issue: Sync fails with "policy not found"**
```bash
# Verify policy exists
objstore replication list

# Check policy ID spelling
objstore replication get --id=your-policy-id
```

**Issue: "no encrypter factory is registered for it"**
```go
// Ensure factories are set after adding policy
manager.AddPolicy(policy)
manager.SetSourceEncrypterFactory(policyID, sourceFactory)
manager.SetDestinationEncrypterFactory(policyID, destFactory)
```

**Issue: High sync latency**
```go
// Use opaque mode if possible
ReplicationMode: common.ReplicationModeOpaque

// Or reduce check interval
CheckInterval: 30 * time.Second
```

**Issue: Objects not syncing**
```bash
# Check if policy is enabled
objstore replication list

# Manually trigger sync to see errors
objstore replication sync --id=policy-id
```

### Debug Mode

Enable detailed logging:
```go
logger := adapters.NewStdoutLogger()
logger.SetLevel(adapters.LogLevelDebug)
```

### Monitoring Sync Results

```go
result, err := manager.SyncPolicy(ctx, policyID)
if err != nil {
    log.Printf("Sync error: %v", err)
}

log.Printf("Sync statistics:")
log.Printf("  Synced: %d", result.Synced)
log.Printf("  Failed: %d", result.Failed)
log.Printf("  Deleted: %d", result.Deleted)
log.Printf("  Bytes: %d", result.BytesTotal)
log.Printf("  Duration: %s", result.Duration)

for _, errMsg := range result.Errors {
    log.Printf("  Error: %s", errMsg)
}
```

---

## Support

For additional help:
- [Main Documentation](../../README.md)
- [Testing Guide](../testing.md)
- [Architecture Overview](../architecture/README.md)
- [GitHub Issues](https://github.com/jeremyhahn/go-objstore/issues)
