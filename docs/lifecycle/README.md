# Lifecycle Policies

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2027-01-02
> Conflicts with this document are defects. Fix them here first.

Lifecycle policies define rules for automatic deletion or archival of objects based on age or other criteria.

## Overview

All storage backends support lifecycle policies that can:
- **Delete** objects after a certain age
- **Archive** objects to long-term storage
- **Manage retention** periods automatically

## Policy Structure

A lifecycle policy consists of:

```go
type LifecyclePolicy struct {
    ID          string        // Unique policy identifier
    Prefix      string        // Key prefix to match
    Action      string        // "delete" or "archive"
    Destination Storage       // Archive destination (if action is "archive")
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

Archive objects to Glacier after 90 days. On the local backend a pass does not apply this policy, because it cannot read a copy back from Glacier; see [How a pass archives](#how-a-pass-archives):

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

The process must be allowed to list the root directory of the store, which is the read permission on Unix. Without it the store does not open: `Configure` returns the permission error, with either lifecycle manager.

Local storage supports **two types of lifecycle managers**:

#### Persistent Manager (CLI Default)

The persistent manager saves policies to disk and is **automatically used by the CLI**:
- **Policies survive process restarts**
- Saved as JSON in `.lifecycle-policies.json` in the storage directory
- Automatically used when using the `objstore` CLI tool
- Best for production deployments

**CLI Usage** (uses persistent manager automatically):
```bash
# Add a policy - saved to storage/.lifecycle-policies.json
objstore policy add cleanup tmp/ 7 delete

# List policies - reads from disk
objstore policy list

# Apply policies manually (for cron jobs)
objstore policy apply

# Policies persist across CLI invocations
```

**Cron Job Example:**
```bash
# Run policy enforcement daily at 2 AM
0 2 * * * /usr/local/bin/objstore policy apply
```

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

**Changes by another process**: the policy file is the only copy of the policies. The manager reads it on every call, so a running server follows a policy that the CLI or another server adds, changes or removes, without a restart. A pass looks the policy up again right before it removes an object, when it already has every other lock it needs, and no policy change is saved until that removal is done. So once a call that removes or changes a policy has returned, no pass removes an object under the old policy. A policy that is added again during a pass, also an equal one, counts as changed, and its objects stay until the next pass. This also holds for a type that embeds `*local.Local` and for the wrapper of `common.NewEncryptedStorage`. Any other wrapper, such as one that keeps the store in a field, hides which add wrote a policy: a pass over it still stops for a policy that was removed or changed, but takes an equal policy that was added again before the pass looked the policy up for the object as the same one. A wrapper that also has no `CurrentPolicy` of the store gives a pass nothing to look the policy up with. The local store then checks itself, under its locks, that it holds an equal policy before it deletes an object, and keeps the object otherwise, also when it never held the policy because the wrapper has rules of its own. For an archive the equal policy must have the same destination too. The store looks for it before the copy and copies nothing when it holds none, or when the values of the destination's type cannot be compared. It checks again as part of the removal, so the object also stays when the policy was removed or changed during the copy. When an object stays for one of these reasons, `ApplyPolicies` returns `common.ErrNotSupported` with the ID of the policy. A pass waits at most 3 seconds for the policies, and not after its context has ended, because it may hold the store lock at that time. The objects then stay, and the pass ends with an error. Without a policy file there are no policies; with one that cannot be read or parsed every call returns an error, and a pass logs the error and acts on no object. A policy in the file whose `Prefix` is missing or `null` counts as such an error, because an empty prefix covers the whole store; a rule for the whole store says `"Prefix": ""`. On Unix and Windows, two processes that change the file at the same moment take turns through a lock on `.tmp-<policy file name>.lock` beside it; that name is reserved, and the file stays in place until `DeleteBucket` removes the bucket it is in. A reader takes the same lock for the moment of the read, so it never sees a change whose save then fails; a process that may not create the lock file, as in a read-only directory, reads without it to show the policies. No pass deletes or archives by such a read: the scheduled pass logs the error and does nothing, and `ApplyPolicies` returns it at the first object that is due. A platform without file locks refuses to add or remove a policy with `common.ErrNotSupported`, before anything is written, and still shows the policies.

`ApplyPolicies` makes the same check before each action on a local backend, also when the store is wrapped for client-side encryption. On other backends it uses the policies it read at the start of the pass.

**Policy file name**: the default file is `.lifecycle-policies.json` in the storage directory. The setting may write that name in other letter case and still means this file. On a file system that tells letter case apart, a store that uses it does not open when the directory holds a file with the name in other letter case, such as `.Lifecycle-Policies.json`: read that file, then rename or remove it. Any other `lifecyclePolicyFile` is a file below `.tmp-lifecycle` in the storage directory: `conf/policies.json` is stored as `.tmp-lifecycle/conf/policies.json`. The setting may include that directory: `.tmp-lifecycle/conf/policies.json` names the same file. Both names are reserved in every store, also in one with other settings, so no object can have them. A `local` store also refuses a key below the default name, such as `.lifecycle-policies.json/x`, because that key would need a directory in the place of the policy file. The other backends accept it. The store does not open when the name has a parent segment (`..`), or is one the store keeps for something else: a metadata sidecar, a temporary file, the multipart staging directory or the replication policy file.

`.tmp-lifecycle` and the directories in it may be symbolic links to other directories in the store, but not to the storage directory itself. A policy file would then have the name of an object, and a store with other settings could overwrite it. While there is such a link, a store with a persistent lifecycle manager does not open, and every call that reads or changes an object or the policies fails with `ErrInvalidArgument`, in every `local` store on the directory. Remove the link to use the directory again.

The policy file itself must not be a symbolic link, because the file it leads to may be an object that a client wrote. The same holds for its lock file and for the file it is staged in. The store looks at the name each time it opens one of them. A store whose policy file is a link does not open, and when a link takes the place of the file later, every call that reads or changes the policies fails with `ErrInvalidArgument` and a pass removes nothing. Put the file itself there.

**Move a policy file with a custom name**: an older release stored `conf/policies.json` under that name in the storage directory. A server with other settings may have let a client write there, so the file is not read. When it exists and `.tmp-lifecycle/conf/policies.json` does not, the store does not open, and the error names both paths. A file with a metadata sidecar beside it (`conf/policies.json.metadata.json`) is an object that a client stored: the store opens, and a warning names both paths. Stop every process that uses the directory, read the file, and move it if its policies are yours:

```bash
cd /var/data
mkdir -p .tmp-lifecycle/conf
mv conf/policies.json .tmp-lifecycle/conf/policies.json
```

If the file is an object that a client stored, leave it and create `.tmp-lifecycle/conf/policies.json` with the content `{"policies":[]}`. Once the new file exists, the old name is an ordinary object key.

**Servers**: every server binary (`objstore-server` and the single-transport
`objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server` and
`objstore-mcp-server`) passes the `lifecycle` configuration section to a local
backend: `lifecycle.run`, `lifecycle.manager`, `lifecycle.policy_file` and
`lifecycle.interval`, set in the config file, as `OBJSTORE_LIFECYCLE_*`
environment variables, or with the `-lifecycle-run`, `-lifecycle-manager`,
`-lifecycle-policy-file` and `-lifecycle-interval` flags. Other backends
ignore the section and log that they do.

#### One scheduled pass for all buckets

An application that opens a `local` bucket set with `local.NewBuckets` can set `runLifecycle` to `"true"` and `lifecycleInterval` for it. Every interval, which is one hour by default, one pass goes over all buckets in the order of their names:

- Each bucket has its own policies. Get its store with `Bucket` and call `AddPolicy` on it. A bucket without policies keeps its objects.
- With the persistent manager each bucket keeps its policies in its own directory, under the policy file name, which no object key can have. They are there after a restart. With the in-memory manager they are lost at `Close`, and also when `SetAtRestEncrypterFactory` is called, because each bucket then gets a new store.
- A bucket that is created later is part of the next pass.
- A bucket that does not open, for example because its policy file is damaged, is logged as an error and skipped. The pass goes on with the others.
- Passes never overlap. A pass that takes longer than the interval delays the next one.

`Bucket` returns the same store on every call, so a pass and a writer use the same key locks. Do not close that store yourself. `Close` of the bucket set stops the pass, waits for the one under way and closes the stores. `DeleteBucket` closes the store of the bucket it removes. A call on a closed store returns an error that wraps `os.ErrClosed`. Every bucket opened so far keeps one directory open, and a pass opens all buckets, so the limit of open files of the process must be higher than the number of buckets.

A `local` store that is configured with `bucketRoot` and `runLifecycle` runs this pass too. `Close` of the store, or a second `Configure`, stops it and closes the stores of the buckets.

The servers of this project do not open a bucket set yet, so no setting of theirs starts this pass.

#### In-Memory Manager

The in-memory manager is available for programmatic use when you don't need persistence:
- Tracks policies in memory
- **Policies are lost on process restart**
- Automatically applies policies on a schedule
- Best for testing and development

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

**Important Note**: Archive policies with `Destination` cannot be fully persisted, as the `Archiver` interface cannot be serialized. After a restart, you must re-register archive destinations before archive policies will work. A registered destination also stops applying when another process changes the policy or adds it again, also an equal one. Only the server that added the policy last archives, to its destination. The other servers log a warning and archive nothing for the policy until they add it again.

**Object age**: an object's age is the time since its metadata `LastModified`, the value `GetMetadata` and `ListWithOptions` report (an object with no metadata sidecar falls back to the data file's modification time). The scheduled pass and a manual `ApplyPolicies` (`objstore policy apply`) both use it, so they expire the same objects. `UpdateMetadata` sets `LastModified` to the time of the update, so updating an object's metadata restarts its retention period.

**Unreadable metadata**: when an object's metadata sidecar exists but cannot be read, does not parse or has no `LastModified`, the object's age is unknown. The scheduled pass, `ApplyPolicies` and `objstore policy apply` skip the object, and a warning names its key. `ListWithOptions` still lists it, with its file's size and modification time, and logs a warning. Repair the sidecar, or call `UpdateMetadata` on the object to write a new one, and the policies apply to it again.

### Amazon S3

S3 policies are **stored in S3 configuration** using native S3 lifecycle rules:
- Policies persist across restarts
- Managed by S3 service
- May take up to 24 hours to apply
- A rule counts whole days, so `Retention` is rounded up: 36 hours become 2 days
- An `archive` policy is a transition to the Glacier storage class in the same bucket. `Destination` is not used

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
- May take up to 24 hours
- A rule counts whole days, so `Retention` is rounded up: 36 hours become 2 days
- An `archive` policy sets the storage class `ARCHIVE` in the same bucket. `Destination` is not used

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
- Applied automatically
- `Retention` is rounded up to whole days: 36 hours become 2 days
- An `archive` policy moves the blob to the archive tier in the same container. `Destination` is not used
- The rule goes into the management policy of the storage account, with the prefix `<container>/<prefix>`. This needs the management client, which needs the settings `subscriptionID` and `resourceGroup` and an Azure AD identity from the environment. Without it the policy methods return `common.ErrNotSupported`

```go
azure, _ := factory.NewStorage("azure", map[string]string{
    "accountName":    "myaccount",
    "containerName":  "data",
    "subscriptionID": "my-subscription-id",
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

### What a manual pass deletes

`ApplyPolicies` and `objstore policy apply` delete an object only if it is still the one they listed, so an object that is replaced during the pass is kept. A backend that cannot delete on that condition deletes nothing in a manual pass:

| Backend | Delete policy in a manual pass | Archive policy in a manual pass |
|---------|--------------------------------|---------------------------------|
| Local | Deletes the object if it is unchanged since the listing | Archives the object if it is unchanged since the listing |
| Memory | Deletes the object if it is unchanged since the listing | Not supported |
| GCS | Deletes the object if its generation and metageneration are unchanged since the listing | Not supported. The provider's own lifecycle rules archive |
| Azure | Deletes the blob if its ETag is unchanged since the listing | Not supported. The provider's own lifecycle rules archive |
| S3 | Not supported. The provider's own lifecycle rules delete | Not supported. The provider's own lifecycle rules archive |

On GCS and Azure a pass compares the modification time with the one in the listing, and then deletes on the condition that the revision it read with that time is still the current one. Azure keeps the time in whole seconds, so a pass does not notice a blob that was replaced in the second of its listed time, after the listing.

`ApplyPolicies` leaves out a stored policy that fails the check of [Policy Validation](#policy-validation), and logs an error with its ID. It also leaves out a policy that the backend does not support, and an archive policy without a destination. It applies the other policies, and returns its counts together with an error that wraps `common.ErrNotSupported` and names the policies it left out for one of the last two reasons. `objstore policy apply` without a server refuses every backend but `local`; see [Using the CLI](../usage/cli.md#policy) for its limits.

A store wrapped for client-side encryption acts as the backend under it. An archive from it copies the stored bytes, which are encrypted.

An object whose listing has no modification time is left alone, and a warning names its key. At its end the pass returns an error that wraps `common.ErrNotSupported` and gives the number of these objects. An apply request to a server then fails with that text: 501 on REST and QUIC, `Unimplemented` on gRPC, and `-32006` on the Unix socket and MCP. The pass has acted on the other objects all the same. If the scheduled pass of the local backend cannot read a directory, the objects in it stay. The pass logs one error with the name of the directory and goes on with the other directories. At its end it logs that it is not complete. If a policy is removed or changed during a pass on the local backend, the pass stops applying it, and its other objects stay. So when a policy gets another archive destination during a pass, the rest of its objects go to the new destination on the next pass.

### How a pass archives

This holds for the scheduled pass of the local backend, for `ApplyPolicies` and for `objstore policy apply`. For each expired object the pass:

1. copies the revision it judged to the destination;
2. reads the copy back from the destination;
3. compares the SHA-256 of what it read with that of what it sent;
4. removes the object only if both are equal.

The copy goes below the store's own prefix at the destination. Its name is `<archive ID>/<key>`, for example `I2MOO5BDZY5M2NRZYHQ7QXY34D/logs/app.log`. So several stores may archive to one destination, and none replaces the copy of another.

A key has at most 1024 bytes, so a key of more than 997 bytes does not fit behind the prefix. Its copy has the name `<archive ID>/long-key-sha256-<digest>`. The digest is the SHA-256 of the key, in hexadecimal. A key that itself starts with `long-key-sha256-`, in upper or lower case, gets such a name too.

- To find the copy of a known key, compute the digest: `printf %s "$key" | sha256sum`.
- The name does not hold the key, so the pass keeps the key at the destination too; see [Find the key of a copy](#find-the-key-of-a-copy).

Some file systems take two keys for one name, for example `logs/A` and `logs/a`. A key with capital letters, characters not in ASCII, a backslash, `~` or `:$`, or with a path part that ends in a dot, a space or a colon, has a directory of its own: `<archive ID>/key-sha256-<digest>/<key>`. A key that starts with `key-sha256-` has one too. The digest is the SHA-256 of the key, in hexadecimal. The destination may list the rest of the name in another spelling, so the pass keeps the key of such a copy too. Such a key of more than 921 bytes gets the `long-key-sha256-` name.

A destination that keeps objects as files cannot hold a file and a directory with one name, as the copies of `reports` and `reports/january` need. The copy that comes later, in either order, gets a second name: the one with the digest, `<archive ID>/key-sha256-<digest>/<key>`, or the `long-key-sha256-` name when that is too long. The earlier copy stays as it is.

- No other key can have the second name, because a key that itself starts with `key-sha256-` or `long-key-sha256-` is always copied under its own digest.
- When a later pass archives the key again and the copy under the second name has the same content and metadata, the pass keeps that copy and writes no other.
- When a key has a copy under both names, the one named `<archive ID>/<key>` is the later one.

#### Find the key of a copy

The name of the copy says where its key is. Look at the name first, never at the metadata: an object can have an entry `archived_key_base64` of its own, with any value.

| Name at the destination | Key |
|-------------------------|-----|
| `<archive ID>/key-sha256-<digest>.key` | This is no copy. Its content is the key that has this digest |
| `<archive ID>/key-sha256-<digest>/<rest>` | Test `<rest>`, then the kept key |
| `<archive ID>/long-key-sha256-<digest>` | Test the kept key |
| `<archive ID>/<rest>`, any other | `<rest>` is the key |

The kept key is in one of two places. Test both:

1. the content of the object `<archive ID>/key-sha256-<digest>.key`, which is the key and nothing else;
2. the entry `archived_key_base64` in the custom metadata of the copy, which is the key in base64.

To test a key, compute its SHA-256. If it is the digest in the name of the copy, this is the key. If not, do not use it: a restore under that key could replace another object. For example, for the entry:

```bash
printf %s "$entry" | base64 -d | sha256sum
```

- The pass uses the metadata entry when the destination keeps metadata and the entry fits. It writes the `.key` object when the object has 100 entries already, when its metadata would have more than 2048 bytes with the entry, when it has an entry of that name (in upper or lower case), or when the destination keeps no metadata.
- The entries of the object itself always stay as they are in the copy.
- The pass reads a `.key` object back before it removes the source. If that fails, the object stays and the next pass tries again.
- Do not delete a `.key` object while the copy with its digest exists.

About the archive ID:

- The archive ID is made at the store's first archive. It is kept in the file `.tmp-objstore-archive-id` in the store directory. All stores and processes on that directory use it. In a multi-bucket store each bucket has its own.
- If you copy a store directory and put the copy into service beside the original, first remove this file from the copy. If you do not, both stores archive below the same prefix, and one can replace the copies of the other.
- A store whose file is removed archives below a new prefix. The copies below the old prefix stay where they are.
- If the file has other content or cannot be read, nothing is archived and the objects stay, until an operator repairs or removes the file. The scheduled pass logs one error and still applies the delete policies.
- An earlier release wrote each copy under the object's own key. Those copies stay there. A pass does not move, replace or remove them.

What follows from this:

- An archive costs one more read of the whole object from the destination.
- If the copy does not verify, or cannot be read, the object stays and the next pass copies it again.
- An archive is not atomic. If a pass stops between the copy and the removal, the object is in both places, and the next pass copies it again.
- An object that is replaced during the copy stays. The destination then holds the old revision.
- The destination must have the method `GetWithContext`. Every storage backend has it. `glacier`, `azurearchive` and any other archiver that has only `Put` do not. A pass copies nothing to them and the objects stay. The scheduled pass logs one warning for each such policy. `ApplyPolicies` and `objstore policy apply` name the policy in their error.
- A pass does not copy an object with custom metadata to a destination that cannot store metadata and give it back, and the object stays. The metadata would be lost with the source. The ID of the key of an object of the client-side encryption is custom metadata too. The objects of the policy without custom metadata are archived. The scheduled pass logs one warning for each such policy. A direct `Archive` keeps the source, so it refuses only an object with a key ID.
- The policy file does not keep the destination. After a restart, and in `objstore policy apply` without a server, an archive policy has none until it is added again. A pass archives nothing for it and its objects stay. `ApplyPolicies` and `objstore policy apply` name the policy in their error, also when none of its objects is due. The scheduled pass leaves it out and logs one warning.
- The destination must not be the store itself. A pass and a direct `Archive` refuse a destination that is the same store or another `local` store on the same directory or below it, and the objects stay. They also refuse a `local` store whose path now leads to another directory than the one it opened, for example after a change of a symbolic link. Open that store again to archive to it. Such a store behind a wrapper of your own refuses the copy itself, before it writes, when the wrapper passes on the context or the reader it was given. The scheduled pass leaves the policy out and logs one warning. `ApplyPolicies` and `objstore policy apply` name the policy in their error.
- A destination of a type this module does not know must show that it is another store. It does when a `local` store in another directory takes the copy and is given the context or the reader of the call. When nothing shows it, the copy may be in the store directory itself, under a name and with a content that tell nothing, so the source stays, also when the copy reads back as it was sent. The scheduled pass then leaves the policy out after the first copy and logs one warning. `ApplyPolicies` names the policy in its error. The pass does not remove the copy: look at it and remove it yourself. A `local` store, `memory`, `s3`, `gcs` and `azure` are known, also when they are wrapped for client-side encryption. To archive to one of them, use it as the destination and not a wrapper of your own around it.
- One archive runs at a time in a store directory, in all processes together. Puts, reads and deletes do not wait for it.
- The destination holds one copy for a key of a store below its prefix: the last revision archived.

A direct `Archive` call is different: it only copies. It does not read the copy back, and it does not remove the object. It writes to the object's own key, without the prefix, as before. When a wrapper passes the context or the reader on to the store itself or to a `local` store below it, that store writes nothing and the call returns `common.ErrNotSupported`. It can return `common.ErrUnavailable` while another archive of the store runs. On a platform without the lock, or when the process may only read the store directory, it copies without it.

### Several processes on one directory

Several processes, such as servers and the CLI, may use one `local` directory. A store lock keeps a pass in one process from deleting an object that another process has just replaced. A second lock, the archive lock, lets one archive run at a time. An object is a data file and a metadata file, and the publication locks order the writers of one object: a put, a multipart upload, a metadata update and a delete each change both files before the next one starts. So the metadata always belongs to the data beside it. This needs:

- a release with all these locks in every process;
- the same user for every process, because only the owner can open the lock files;
- one host, or a file system that carries `flock` locks between hosts.

The store lock file is `.tmp-objstore.lock` and the archive lock file is `.tmp-objstore-archive.lock`, both in the root of the store. A pass that waits for the store lock holds `.tmp-objstore-turn.lock` beside them until it has the lock, and new writes wait for that, so steady writers in any number of processes do not keep a pass waiting. The publication lock files are `.tmp-objstore-publish-00.lock` to `.tmp-objstore-publish-15.lock`. A hash of the key selects one of them, so writers of different keys seldom wait for each other. A symbolic link to a directory inside the store gives an object a second key. A write to a key below such a link takes all publication locks, so it takes turns with every other write, also one that uses the other key. A directory that is mounted at a second place in the store (a bind mount) is not noticed: write its objects under one key only. The archive ID file, `.tmp-objstore-archive-id`, and the file with which [a server holds its store](#a-server-holds-its-store), `.tmp-objstore-hold`, are beside them. The names are reserved, so no object can have them. Do not remove the lock files while the store is in use.

A key with a character outside ASCII takes all publication locks too. Some file systems take two spellings for one name, such as the composed and the decomposed form of `café`, or `straße` and `strasse`. Which spellings are equal depends on the file system, so the store does not guess. The cost:

- Such a write takes turns with every other write to the store directory, in all processes. It opens 16 lock files instead of one.
- The locks are held only while the finished files get their names, or while an object is deleted. The data is written before that, so a large object does not keep other writes waiting for its upload.
- Within one process a metadata update also keeps its turn while it writes the new metadata file.
- Reads and listings take no publication lock and do not wait.
- With many writers at the same moment, keys in plain ASCII are faster.

A put, a metadata update, a delete or a pass waits up to ten seconds for the store lock, and the first three as long again for the publication lock. After that such a call fails with `common.ErrUnavailable`. `ApplyPolicies` stops and returns its counts with that error. The scheduled pass logs an error and ends, and the next pass starts over.

An archive waits up to ten seconds for the archive lock. After that `ApplyPolicies` stops with `common.ErrUnavailable`. The scheduled pass logs one error, archives nothing more in that pass and goes on with the `delete` policies. The next pass tries again.

The locks exist on Linux, macOS, FreeBSD, NetBSD, OpenBSD and DragonFly BSD. On other platforms, such as Windows, a pass deletes and archives nothing. Windows has the lock of the policy file only. Puts, metadata updates and deletes work there without the locks. Two processes that write one key there at the same moment can leave the data of one beside the metadata of the other, so use one process for each directory.

#### A server holds its store

A server that has a `local` store open holds it until it stops. While one or more servers hold a store, a process that is not a server cannot change its policies:

- `objstore policy add` and `objstore policy remove` without `--server` fail, and the policy file stays as it is. The answer is `a server holds the store "<path>": make the policy change through the server`. Send the change to the server with `--server`, or stop every server on the directory first.
- `objstore policy list` and `objstore policy apply` work as they do without a server.
- Each server on the directory can change the policies.

The command waits up to one second before it is refused. A server that starts while a policy change is being made waits for the end of the change before it reads the policies.

The hold is a lock on the file `.tmp-objstore-hold` in the root of the store, not the file itself. A server that is killed leaves the file without a lock, and the next policy change is made: there is nothing to clean. Do not remove the file while the store is in use.

A server does not hold its store in these cases, and a policy change beside it is made:

- The platform has no such lock (see the list above). Windows is one of them.
- The server may not create or open the file, or the file system is read-only.

In both cases the server starts and logs one warning. In two more cases the CLI does not see the server, and nothing is logged:

- The server runs a release without the hold.
- The server runs on another host, and the file system does not carry `flock` locks between hosts.

An application that embeds the `local` backend and serves it to others sets `holdStore` to `"true"` in the settings of the backend. `Close` ends the hold. While the hold is there, `AddPolicy` and `RemovePolicy` of a store opened without the setting return `common.ErrUnavailable`, in the same process too. The buckets of a multi-bucket store take no hold.

### Backup repositories

No `delete` or `archive` rule may cover a backup repository. A rule covers one when its prefix is the start of the repository's prefix, is empty, or lies inside the repository. Such a rule removes data that kept snapshots still need, because it knows only the age of an object. The retention of a repository is the `prune` of the [backup agent](../backup-agent/README.md) and nothing else.

A bucket that holds a backup repository gets no policy at all.

Nothing checks this yet: neither the server nor the backup agent refuses such a rule. The check in the agent is pending (#384). Until then, compare `objstore policy list` with the prefix of each repository before you add a rule or start a server on a store with backups.

### Provider rules a manual pass does not apply

S3, GCS and Azure rules can hold conditions that a `LifecyclePolicy` cannot: object tags, object size, a second prefix, a suffix, a storage class, a version state, a blob type, a fixed date. `GetPolicies` still lists such a rule when it has an action a policy can name, and the provider goes on applying it. `ApplyPolicies` does not apply it: it applies the other policies and returns `common.ErrNotSupported` with the IDs of the rules it left to the provider, those `GetPolicies` cannot list included. An Azure rule without a prefix covers every container of the account and is left to Azure too. So is an Azure rule whose age has a part of a day, also one that an earlier release wrote. Remove such a rule and add the policy again to get whole days. A pass applies only a rule that one prefix and one age describe in full. A pass reads the rules once, for at most ten seconds and not after its context has ended; without an answer by then `ApplyPolicies` acts on no object and returns `common.ErrUnavailable` or the error of the context. `AddPolicy` refuses a policy with the ID of such a rule with `common.ErrProviderOnlyPolicy`, because the new rule would match more objects. The backends, the facade and the remote clients also refuse a policy that `GetPolicies` of another store returned for such a rule in the same process.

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

### Remove Policy

```go
err := storage.RemovePolicy("policy-id")
```

Azure keeps the rules of all containers in one list of the storage account. `RemovePolicy` of an Azure store removes only a rule whose prefixes all lie in the container of the store. A rule that also covers another container, such as one without a prefix, stays, and the call returns `common.ErrInvalidArgument`: remove such a rule in the lifecycle management of the storage account.

**Known limit on Azure**: `AddPolicy` and `RemovePolicy` read the whole list, change it and write all of it back. The stores of one process take turns for each storage account, so none of them loses the rule of another. Nothing does this between processes, because the Azure SDK offers no precondition for the write. When a second process, or a person in the Azure portal, changes the rules between the read and the write, that change is lost without an error. Let only one process change the rules of a storage account, and do not change them in the portal at the same time.

### List Policies

```go
policies, err := storage.GetPolicies()
for _, p := range policies {
    fmt.Printf("Policy: %s, Prefix: %s, Action: %s\n",
        p.ID, p.Prefix, p.Action)
}
```

### Policy requests to a server

A policy request may have 1 MiB at most, on every transport. A larger one is refused before the policy is read, and nothing is stored. When the request size limit of the server is lower than 1 MiB, that limit applies, with the error the server gives for any request over it.

| Transport | Requests with the 1 MiB limit | What is measured | Error above 1 MiB |
|---|---|---|---|
| REST, QUIC | List, add, remove, apply | The body, with and without a `Content-Length` | 413, `request body too large` |
| Unix socket | List, add, remove, apply | The `params` | `-32602` (invalid params), `... must be one JSON object of at most 1 MiB` |
| MCP | List, add, remove, apply | The `arguments` of the tool; a call with more than one `arguments` is refused | `-32602` (invalid params), `... must be one JSON object of at most 1 MiB` |
| gRPC | Add | The `AddPolicyRequest` message as received, without compression | `InvalidArgument`, with the message of the Unix socket |

These rules hold on REST, QUIC, the Unix socket and MCP for all four requests. An error is 400 on REST and QUIC, and `-32602` on the other two.

- On REST and QUIC, a body that is not empty must be one complete JSON object. List, apply and remove need no body. On the Unix socket the `params`, and on MCP the `arguments`, must be an object when they are present.
- The request cannot name a bucket, also not in the query of REST and QUIC: it acts on the store the server is bound to.

## Archive Destinations

Policies with `action: "archive"` require a destination on the `local` backend; see [Policy Validation](#policy-validation). A pass of the local backend archives only to a destination it can read back, so not to AWS Glacier or the Azure archive tier; see [How a pass archives](#how-a-pass-archives).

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
- Move files to cheaper/slower storage on a different mount
- Archive to external USB drives or network-attached storage
- Transfer files to backup servers over mounted filesystems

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

### Azure Archive Tier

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

One check decides whether a policy is valid. Every `AddPolicy` and every server makes it before anything is stored:

- `ID` is not empty;
- `Action` is `delete` or `archive`;
- `Retention` is greater than zero.

```go
// Invalid: missing ID
policy := common.LifecyclePolicy{
    Prefix: "data/",
    Action: "delete",
    Retention: 30 * 24 * time.Hour,
}
err := storage.AddPolicy(policy) // Returns ErrInvalidPolicy

// Invalid: unsupported action
policy := common.LifecyclePolicy{
    ID:        "bad",
    Action:    "compress", // Not supported
    Retention: 30 * 24 * time.Hour,
}
err := storage.AddPolicy(policy) // Returns ErrInvalidPolicy

// Invalid on an in-memory manager: archive without destination
policy := common.LifecyclePolicy{
    ID:        "bad-archive",
    Action:    "archive",
    Retention: 30 * 24 * time.Hour,
    // Missing Destination
}
err := storage.AddPolicy(policy) // Returns ErrInvalidPolicy
```

A policy that fails the check is not stored, and a stored policy with its ID stays as it is. The error wraps `common.ErrInvalidPolicy` and `common.ErrInvalidArgument` and names the field. For the retention it wraps `common.ErrInvalidRetention` too, which every server and client also returns for a value that is too large. A server answers with its invalid-argument error.

The in-memory managers of the `local` and the `memory` backend also refuse an `archive` policy without a `Destination`, with the same two errors. The persistent manager stores such a policy, because its file never keeps the destination; a pass leaves the policy out with a warning. S3, GCS and Azure do not use the `Destination`: the provider moves the object to its archive class.

**Stored policies that fail the check**: a policy file written by hand or by an earlier release can hold one. The store opens, and `GetPolicies` lists the policy. Every pass leaves it out, deletes and archives nothing by it, and logs an error with its ID. The other policies act. Remove the policy, or add a valid one with its ID.

## Best Practices

1. **Use specific prefixes**: Narrow scopes reduce unintended deletions
2. **Test policies**: Verify on test data before production
3. **Monitor execution**: Track what gets deleted/archived
4. **Document policies**: Keep records of what policies do
5. **Use appropriate MaxAge**: Balance cost vs. data retention needs
6. **Archive before delete**: Consider archiving valuable data first

## Examples

### Tiered Storage Strategy

```go
// Hot data: keep for 30 days
s3, _ := factory.NewStorage("s3", ...)

// Archive to Glacier after 30 days
glacier, _ := factory.NewArchiver("glacier", ...)
archivePolicy := common.LifecyclePolicy{
    ID:          "to-glacier",
    Prefix:      "data/",
    Action:      "archive",
    Destination: glacier,
    Retention:      30 * 24 * time.Hour,
}
s3.AddPolicy(archivePolicy)

// Delete from S3 after archiving (35 days total)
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
// Keep for 7 years for compliance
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

A `storagefs.StorageFS` keeps files on any storage backend, but its `OpenFile` returns another type than `common.FileSystem` asks for. A small type of your own joins the two:

```go
import (
    "os"

    "github.com/jeremyhahn/go-objstore/pkg/common"
    "github.com/jeremyhahn/go-objstore/pkg/factory"
    "github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

// policyFiles is a common.FileSystem on a storage backend. Remove, Rename and
// ReplacesInPlace are those of the StorageFS.
type policyFiles struct{ *storagefs.StorageFS }

func (p policyFiles) OpenFile(name string, flag int, perm os.FileMode) (common.LifecycleFile, error) {
    file, err := p.StorageFS.OpenFile(name, flag, perm)
    if err != nil {
        return nil, err
    }
    return file, nil
}

func newPolicyManager() (*common.PersistentLifecycleManager, error) {
    // The backend that keeps the policies (can be S3, GCS, Azure, etc.)
    policyStorage, err := factory.NewStorage("s3", map[string]string{
        "region": "us-east-1",
        "bucket": "my-lifecycle-policies",
    }, common.Credentials{})
    if err != nil {
        return nil, err
    }
    return common.NewPersistentLifecycleManager(policyFiles{storagefs.New(policyStorage)}, "policies.json")
}
```

Name the policy file, as here: the `local` backend refuses the default name as an object key.

### Custom FileSystem Implementation

You can also implement your own `common.FileSystem` interface:

```go
type MyCustomFileSystem struct {
    // Your implementation
}

func (fs *MyCustomFileSystem) OpenFile(name string, flag int, perm os.FileMode) (common.LifecycleFile, error) {
    // Your custom implementation
}

func (fs *MyCustomFileSystem) Remove(name string) error {
    // Your custom implementation
}

func (fs *MyCustomFileSystem) Rename(src, dst string) error {
    // Your custom implementation: replaces dst with src in one step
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
- **Local backend (programmatic)**: Defaults to in-memory for backwards compatibility, use `lifecycleManagerType: "persistent"` for disk persistence
- **Persistent manager saves**: the policy file is written to `.tmp-<policy file name>.staging` beside it and renamed into place; that name is reserved, so no object key can reach it. A policy change whose save fails is rolled back and never runs. The rename is flushed to disk before the call returns: the directory on Unix, the file itself on Windows, which cannot flush a directory.
- **Cloud backends**: Policies persisted in cloud provider configuration
- **Archive operations**: Not atomic - a pass copies the object, verifies the copy, then removes the original
- **Error handling**: Failed policy actions logged but don't stop execution
- **Custom implementations**: Users can provide their own FileSystem implementation for persistent lifecycle storage

## See Also

- [Storage Backends](../backends/README.md)
- [StorageFS Documentation](../storagefs/README.md)
