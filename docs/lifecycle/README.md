# Lifecycle Policies

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Lifecycle policies define rules for automatic deletion or archival of objects based on key prefix and age.

## Overview

The `local`, `memory`, `s3`, `gcs` and `azure` backends support lifecycle policies that can:
- **Delete** objects after a certain age
- **Archive** objects to long-term storage

`glacier` and `azurearchive` are archive destinations and hold no policies.

## Policy Structure

A lifecycle policy consists of:

```go
type LifecyclePolicy struct {
    ID          string        // Unique policy identifier
    Prefix      string        // Key prefix to match
    Action      string        // "delete" or "archive"
    Destination Archiver      // Archive destination (if action is "archive")
    Retention   time.Duration // Age after which action is taken
}
```

## Creating Policies

### Delete Policy

Automatically delete objects older than 30 days:

```go
policy := common.LifecyclePolicy{
    ID:     "delete-old-logs",
    Prefix: "logs/",
    Action: "delete",
    Retention: 30 * 24 * time.Hour,
}

err := storage.AddPolicy(policy)
```

### Archive Policy

Copy objects older than 90 days from a `local` or `memory` backend to Glacier. The original stays, and every later pass copies it again:

```go
// Create archive destination
glacier, _ := factory.NewArchiver("glacier", map[string]string{
    "region": "us-east-1",
    "vaultName": "long-term-archive",
}, common.Credentials{})

// Create policy
policy := common.LifecyclePolicy{
    ID:          "archive-old-data",
    Prefix:      "data/",
    Action:      "archive",
    Destination: glacier,
    Retention:      90 * 24 * time.Hour,
}

err := storage.AddPolicy(policy)
```

## Backend-Specific Behavior

### Local Storage

Local storage supports **two types of lifecycle managers**:

#### Persistent Manager (CLI Default)

The persistent manager saves policies to disk and is **automatically used by the CLI**:
- **Policies survive process restarts**
- Saved as JSON in `.lifecycle-policies.json` in the storage directory
- Automatically used when using the `objstore` CLI tool
- Use it when policies must survive a restart

**CLI Usage** (uses persistent manager automatically):
```bash
# Add a policy - saved to ./storage/.lifecycle-policies.json (change with --backend-path)
objstore policy add cleanup tmp/ 7 delete

# List policies - reads from disk
objstore policy list

# Apply policies manually (for cron jobs)
objstore policy apply

# Policies persist across CLI invocations
```

Each `policy apply` examines only the first 1000 objects of the store, across all prefixes.

**Cron Job Example:**
```bash
# Run policy enforcement daily at 2 AM
0 2 * * * /usr/local/bin/objstore --backend-path /var/lib/objstore policy apply
```

Use this form only when no other process writes to the directory. While a server runs on it, use `--server` instead: see [One writing process per directory](user.md#one-writing-process-per-directory).

**Programmatic Usage**:
```go
local, _ := factory.NewStorage("local", map[string]string{
    "path":                 "/var/data",
    "lifecycleManagerType": "persistent",           // Use persistent manager
    "lifecyclePolicyFile":  ".lifecycle-policies.json", // Optional, this is the default
}, common.Credentials{})

// Add delete policy - will be saved to disk
policy := common.LifecyclePolicy{
    ID:     "cleanup",
    Prefix: "tmp/",
    Action: "delete",
    Retention: 7 * 24 * time.Hour, // 7 days
}
local.AddPolicy(policy)

// After process restart, the policy will be automatically reloaded
```

#### In-Memory Manager

The in-memory manager is available for programmatic use when you don't need persistence:
- **Policies are lost on process restart**
- Applies policies on a schedule only when the `local` setting `runLifecycle` is `"true"`; for the other ways, see [Applying policies](architecture.md#applying-policies)
- `Close` on the `*local.Local` value stops the schedule; `common.Storage` has no `Close`

```go
local, _ := factory.NewStorage("local", map[string]string{
    "path": "/var/data",
    "lifecycleManagerType": "memory",  // Explicitly use in-memory manager
}, common.Credentials{})

// Add delete policy - stored only in memory
policy := common.LifecyclePolicy{
    ID:     "cleanup",
    Prefix: "tmp/",
    Action: "delete",
    Retention: 7 * 24 * time.Hour, // 7 days
}
local.AddPolicy(policy)
```

**Important Note**: Archive policies with `Destination` cannot be fully persisted, as the `Archiver` interface cannot be serialized. A reloaded archive policy is skipped without an error. After a restart, add the policy again with the same `ID` and its `Destination`. The CLI cannot do this for a later `objstore policy apply`: use `objstore archive` ([CLI](../cli/cli.md#archive)).

### Amazon S3

S3 policies are **stored in S3 configuration** using native S3 lifecycle rules:
- Policies persist across restarts
- Managed by S3 service
- `archive` moves the object to the Glacier storage class and ignores `Destination`
- `GetPolicies` returns only enabled rules that expire or move objects after a number of days
- May take up to 24 hours to apply

```go
s3, _ := factory.NewStorage("s3", map[string]string{
    "region": "us-east-1",
    "bucket": "my-bucket",
}, common.Credentials{})

policy := common.LifecyclePolicy{
    ID:     "s3-cleanup",
    Prefix: "old-data/",
    Action: "delete",
    Retention: 60 * 24 * time.Hour,
}
s3.AddPolicy(policy)
```

### Google Cloud Storage

GCS policies use **native GCS lifecycle management**:
- Policies stored in GCS bucket configuration
- Applied automatically by GCS
- `archive` moves the object to the Archive storage class and ignores `Destination`
- The policy `ID` is not stored: `GetPolicies` returns `rule-0`, `rule-1` and so on, and `RemovePolicy` takes that ID. The number is the position in the list, so read the list again after each change
- `RemovePolicy` removes every rule with the same prefix and age as the named one. An unknown ID returns `ErrPolicyNotFound`
- `AddPolicy` replaces the rules with the same prefix and age, also when their action is different. It does not replace a rule for a `Retention` below one day: that rule is stored with one day, and each `AddPolicy` adds another one
- May take up to 24 hours

```go
gcs, _ := factory.NewStorage("gcs", map[string]string{
    "bucket": "my-gcs-bucket",
}, common.Credentials{})

policy := common.LifecyclePolicy{
    ID:     "gcs-archive",
    Prefix: "archive/",
    Action: "delete",
    Retention: 365 * 24 * time.Hour,
}
gcs.AddPolicy(policy)
```

### Azure Blob Storage

Azure policies use **blob lifecycle management**:
- Policies configured in Azure Blob service
- `archive` moves the blob to the Archive tier and ignores `Destination`
- Applied automatically
- The rules of all containers of the storage account share one list of IDs, and `GetPolicies` shows only those of its own container. `AddPolicy` and `RemovePolicy` with an ID that another container uses replace or remove the rule of that container
- Needs an Azure AD credential from the default credential chain, and the settings `subscriptionID` and `resourceGroup`; without these settings `AddPolicy` and `RemovePolicy` fail with `azure.ErrLifecycleNotAvailable`, and `GetPolicies` returns an empty list
- An error while reading the existing policy counts as "no policy": `GetPolicies` returns an empty list, `RemovePolicy` returns no error, and `AddPolicy` writes a policy that holds only the new rule

```go
azure, _ := factory.NewStorage("azure", map[string]string{
    "accountName":    "myaccount",
    "containerName":  "data",
    "subscriptionID": "00000000-0000-0000-0000-000000000000",
    "resourceGroup":  "my-resource-group",
}, common.Credentials{Secret: accountKey}) // accountKey is an enclave.ByteAccess

policy := common.LifecyclePolicy{
    ID:     "azure-tiering",
    Prefix: "historical/",
    Action: "archive",
    Retention: 180 * 24 * time.Hour,
}
azure.AddPolicy(policy)
```

## Managing Policies

### Add Policy

```go
err := storage.AddPolicy(policy)
if err != nil {
    if errors.Is(err, common.ErrInvalidPolicy) {
        // Handle invalid policy
    }
}
```

A policy with an `ID` that is already in use replaces the old one. `gcs` compares the prefix and age instead.

### Remove Policy

```go
err := storage.RemovePolicy("policy-id")
```

An ID that does not exist is an error only on `gcs` (`ErrPolicyNotFound`).

### List Policies

```go
policies, err := storage.GetPolicies()
for _, p := range policies {
    fmt.Printf("Policy: %s, Prefix: %s, Action: %s\n",
        p.ID, p.Prefix, p.Action)
}
```

## Archive Destinations

On the `local` and `memory` backends, a policy with the action `archive` needs a `Destination`. The other backends ignore it. Archiving copies the object and keeps the source.

`glacier` needs a binary built with the tag `glacier`, `azurearchive` one with the tag `azurearchive`; without the tag `NewArchiver` returns `factory.ErrUnknownArchiver`. `local` is always present. A missing required setting is also an error: `ErrPathNotSet` for `path`, `ErrVaultNotSet` for `vaultName`, `ErrAccountNotSet` for `accountName`, `containerName` or the account key.

### Local Storage

Archive to a different local directory, mount point, or network filesystem:

```go
// Archive to a different local directory (e.g., NFS mount)
localArchiver, _ := factory.NewArchiver("local", map[string]string{
    "path": "/mnt/nfs/backups",
}, common.Credentials{})

policy := common.LifecyclePolicy{
    ID:          "to-nfs-backup",
    Prefix:      "logs/",
    Action:      "archive",
    Destination: localArchiver,
    Retention:      90 * 24 * time.Hour, // 90 days
}
```

**Use cases for local archiver:**
- Archive from local storage to NFS network drive
- Copy files to cheaper/slower storage on a different mount
- Archive to external USB drives or network-attached storage
- Copy files to backup servers over mounted filesystems

### AWS Glacier

```go
glacier, _ := factory.NewArchiver("glacier", map[string]string{
    "region": "us-east-1",
    "vaultName": "archive-vault",
}, common.Credentials{})

policy := common.LifecyclePolicy{
    ID:          "to-glacier",
    Prefix:      "archive/",
    Action:      "archive",
    Destination: glacier,
    Retention:      365 * 24 * time.Hour,
}
```

### Azure Blob container (`azurearchive`)

Blobs get the account's default access tier, not the Archive tier. Set the tier in Azure if you need it.

```go
azureArchive, _ := factory.NewArchiver("azurearchive", map[string]string{
    "accountName":   "myaccount",
    "containerName": "archive",
}, common.Credentials{Secret: accountKey}) // accountKey is an enclave.ByteAccess

policy := common.LifecyclePolicy{
    ID:          "to-azure-archive",
    Prefix:      "cold/",
    Action:      "archive",
    Destination: azureArchive,
    Retention:      730 * 24 * time.Hour, // 2 years
}
```

## Policy Validation

What `AddPolicy` refuses with `ErrInvalidPolicy` depends on the backend:

| Backend | Empty `ID` | `Action` other than `delete` or `archive` |
|---|---|---|
| `s3`, `gcs`, `azure` | Refused | Refused |
| `local` with the persistent manager | Refused | Accepted |
| `local` with the in-memory manager (default), `memory` | Accepted | Accepted |

The `local` manager skips a policy whose action it does not know, and an archive policy with no `Destination`, without an error. No backend checks `Retention`: on `local` and `memory`, zero or a negative value matches every object under the prefix. Check a policy before you add it.

## Best Practices

1. **Use specific prefixes**: Narrow scopes reduce unintended deletions
2. **Test policies**: Verify on test data before production
3. **Monitor execution**: Track what gets deleted/archived
4. **Document policies**: Keep records of what policies do
5. **Use appropriate `Retention`**: Balance cost vs. data retention needs
6. **Archive before delete**: Consider archiving valuable data first

## Examples

### Tiered Storage Strategy

```go
// Hot data: keep for 30 days
s3, _ := factory.NewStorage("s3", ...)

// Move to the Glacier storage class after 30 days
archivePolicy := common.LifecyclePolicy{
    ID:        "to-glacier",
    Prefix:    "data/",
    Action:    "archive",
    Retention: 30 * 24 * time.Hour,
}
s3.AddPolicy(archivePolicy)

// Delete after 35 days in total
deletePolicy := common.LifecyclePolicy{
    ID:     "cleanup-archived",
    Prefix: "data/",
    Action: "delete",
    Retention: 35 * 24 * time.Hour,
}
s3.AddPolicy(deletePolicy)
```

### Log Rotation

```go
local, _ := factory.NewStorage("local", ...)

// Delete logs older than 7 days
policy := common.LifecyclePolicy{
    ID:     "log-rotation",
    Prefix: "logs/",
    Action: "delete",
    Retention: 7 * 24 * time.Hour,
}
local.AddPolicy(policy)
```

### Compliance Retention

```go
// Delete after 7 years. The policy does not prevent an earlier deletion.
s3, _ := factory.NewStorage("s3", ...)

policy := common.LifecyclePolicy{
    ID:     "compliance-retention",
    Prefix: "compliance/",
    Action: "delete",
    Retention: 7 * 365 * 24 * time.Hour,
}
s3.AddPolicy(policy)
```

## Advanced: Custom Lifecycle Storage

For advanced use cases, you can create a persistent lifecycle manager with a custom filesystem implementation. This allows you to store lifecycle policies anywhere that adheres to the `common.FileSystem` interface.

### Using StorageFS

Do not use `storagefs.StorageFS` as the policy filesystem. It does not recognize a missing object on the `local`, `memory` or `s3` backend, so `NewPersistentLifecycleManager` fails when the policy file does not exist yet ([known gaps](../storagefs/engineering.md#known-gaps)). Its `OpenFile` also does not have the signature that `common.FileSystem` needs.

### Custom FileSystem Implementation

The manager only stores policies. It writes `<name>.tmp`, calls `Sync` and `Close`, and then renames the file over `<name>`. No backend accepts it as a setting, so your application reads `GetPolicies` and applies the policies itself.

Implement the `common.FileSystem` interface:

```go
type MyCustomFileSystem struct {
    // Your implementation
}

// OpenFile returns an error that matches os.ErrNotExist when the file does not exist.
func (fs *MyCustomFileSystem) OpenFile(name string, flag int, perm os.FileMode) (common.LifecycleFile, error) {
    // Your custom implementation
}

func (fs *MyCustomFileSystem) Remove(name string) error {
    // Your custom implementation
}

// Rename atomically replaces dst with src.
func (fs *MyCustomFileSystem) Rename(src, dst string) error {
    // Your custom implementation
}

// Create lifecycle manager with custom filesystem
customFS := &MyCustomFileSystem{}
lifecycleManager, _ := common.NewPersistentLifecycleManager(customFS, "policies.json")
```

This allows you to:
- Store policies in a database
- Encrypt policy files
- Use network filesystems
- Implement custom versioning
- Add audit logging

## Implementation Notes

- **CLI (local backend)**: Automatically uses persistent lifecycle manager, policies saved to `.lifecycle-policies.json`
- **Local backend (programmatic)**: Defaults to in-memory; use `lifecycleManagerType: "persistent"` for disk persistence
- **Cloud backends**: Policies persisted in cloud provider configuration
- **Archive operations** (`local` and `memory` backends): the object is copied to the destination and the original is kept, so each later pass copies it again
- **Error handling** (local backend): a failed action does not stop the pass, and its error is not returned; `objstore policy apply` prints it to standard error
- **Custom implementations**: Users can provide their own FileSystem implementation for persistent lifecycle storage

## See Also

- [Storage Backends](../backends/README.md)
- [StorageFS Documentation](../storagefs/README.md)
