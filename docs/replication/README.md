# Replication

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Replication copies objects from one storage backend to another. A policy names the source, the destination and an optional key prefix. Each sync of the policy lists the source and copies the objects that differ at the destination. A sync never deletes an object at the destination.

## First policy

This sequence replicates one local directory to another. It uses the gRPC server, because the CLI manages replication policies over gRPC only ([Interfaces](#interfaces)).

```bash
make build-cli build-server
mkdir -p /tmp/objstore-demo
```

Start the server in one terminal. Policies that name a `local` backend are refused without the second flag; use it only where every client may use the filesystem access of the server's user.

```bash
bin/objstore-grpc-server -path /tmp/objstore-demo/data -replication-allow-client-local-backends
```

In a second terminal, store an object, add the policy and run it:

```bash
echo hello > hello.txt
bin/objstore --server 127.0.0.1:50051 --server-protocol grpc put hello.txt docs/hello.txt

bin/objstore --server 127.0.0.1:50051 --server-protocol grpc replication add demo local local \
  --source-path /tmp/objstore-demo/data --dest-path /tmp/objstore-demo/replica
bin/objstore --server 127.0.0.1:50051 --server-protocol grpc replication trigger demo
bin/objstore --server 127.0.0.1:50051 --server-protocol grpc replication status demo
```

`trigger` prints the number of objects synced, deleted and failed. Read the copy directly from the destination directory:

```bash
bin/objstore --backend-path /tmp/objstore-demo/replica list
bin/objstore --backend-path /tmp/objstore-demo/replica get docs/hello.txt
```

## Where policies run

| Program | Creates and runs policies | Runs them on a schedule |
|---|---|---|
| `objstore-server`, `objstore-grpc-server`, `objstore-rest-server`, `objstore-quic-server`, `objstore-mcp-server` | yes, on request | no |
| `objstore` CLI | only through a server | no |
| Go application | yes | yes, with `RunInBackground` |

A server enables replication when its storage path (`-path`) is set. It stores the policies in `.replication-policies.json` in that directory, and reads them again at start. If the file cannot be loaded, the server logs a warning and runs without replication. One policy that names a `local` backend is enough for that when the server starts without `-replication-allow-client-local-backends`: none of the policies in the file is loaded. The `memory` storage backend does not support replication, so a server with `-backend memory` has none.

To run policies on a schedule with the server binaries, trigger them from a scheduler such as cron.

## Policy fields

| Field | Meaning |
|---|---|
| `id` | Required. Adding a policy with an existing ID replaces it. |
| `source_backend`, `destination_backend` | `local`, `s3`, `gcs` or `azure`. The program must be built with the backend's tag (`awss3`, `gcpstorage`, `azureblob`); a sync of a policy whose backend is not in the build fails. `memory` is accepted but not useful: each sync opens a new, empty store. `local` needs `replication.allow_client_local_backends` ([Server configuration](../servers/README.md)). |
| `source_settings`, `destination_settings` | Settings of each backend, such as `path`, `bucket` and `region` ([Storage backends](../backends/user.md)). Do not put credentials here; adding a policy that has them is refused. |
| `source_prefix` | Replicate only keys under this prefix. Empty means every key. |
| `check_interval` | Required and positive over REST, QUIC and MCP. Stored and returned, but no scheduler reads it. The value is in seconds over REST, gRPC, QUIC and MCP; REST and gRPC name it `check_interval_seconds`. The largest safe value is 9223372036 seconds; the client must keep to it, because the servers do not refuse a larger one and store a different interval. The Unix socket takes a Go duration string such as `10m` in `schedule`, and ignores a value it cannot parse. In Go and in the policy file it is a `time.Duration` (nanoseconds). |
| `enabled` | A sync of all policies skips a disabled policy. Triggering a disabled policy by its ID runs it. |
| `replication_mode` | `transparent` (default) or `opaque` ([Encryption](#encryption)). |
| `encryption` | Optional ([Encryption](#encryption)). |

**An `s3` destination needs a `local` source.** The `s3` backend can upload only from a reader that can seek, and a sync passes it the reader of the source. The readers of `s3`, `gcs` and `azure` cannot seek, so Amazon S3 refuses the copies and the objects count as failed. This includes a policy from `s3` to `s3`; use the replication of the storage service for that.

**Leave the `source` [encryption](#encryption) layer disabled for a `transparent` copy from `local` to `s3`.** The enabled layer replaces the reader of the file with one that cannot seek, so Amazon S3 refuses every object that is not empty. This holds without an encrypter factory, as on a server, and with a factory whose decrypted reader can seek. The factory of a `backend` or `destination` layer replaces the reader too, and its reader must be able to seek.

The servers use the default credential chain of the provider for `s3` and `gcs`. The `azure` backend has no such chain: it needs a storage account key, and the servers have no way to supply one, so a sync of a policy that names `azure` fails on them. Replication from or to Azure needs a Go program that embeds the library and sets a `replication.CredentialProvider`, which supplies credentials per policy and side.

## Change detection

A sync lists the source under the prefix and reads the metadata of each key at the destination. It copies the object when the first rule that applies says so:

1. The destination has no metadata for the key, or reading it fails: copy.
2. Both sides have an ETag and the ETags differ: copy.
3. The sizes differ: copy.
4. The source was modified after the destination: copy.

**A repeat sync from `gcs` or `azure` fails.** These two backends list objects without metadata, and rules 2 to 4 need the metadata of the source. When the destination already has metadata for a listed key, the sync panics while it compares the two sides. It copies nothing, also no new objects, and returns no result and no failure counts. A server recovers from the panic and the request fails. A Go program stops unless it recovers; with `RunInBackground` it cannot, because the sync runs in a goroutine of the library. The first sync to an empty destination works. Use `local` or `s3` as the source of a policy that runs more than once.

Three more consequences:

- **A `local` source copies only objects that have a metadata file.** A file that another program placed in the directory is listed, but its copy fails with `ErrMetadataNotFound` and counts as failed on every sync. Store objects through go-objstore.
- **Unchanged objects can be copied again.** Backends compute ETags in different ways, so ETags can differ for equal content. The ETag of the `local` backend contains the time the copy was written, so a policy with a `local` destination normally copies every object on every sync.
- **Deletes are not replicated.** An object deleted at the source stays at the destination.

## Sync

A sync copies objects one at a time. A parallel sync uses a pool of workers, 4 by default. REST, QUIC and the Go API can request one; gRPC, MCP and the Unix socket cannot. In Go, `SyncAllParallel(ctx, workerCount)` syncs every enabled policy this way; a `workerCount` of 0 or less selects the default.

An object that fails is counted, its error is added to the result, and the sync continues with the next object. The next sync tries it again.

The servers run a triggered sync inside the request, so a long sync meets the time limits of the interface:

| Interface | Limit |
|---|---|
| REST, MCP over HTTP | 60 seconds to write the response. The client gets no result from a sync that takes longer. |
| QUIC | `-writetimeout`, 30 seconds by default. A sequential sync is cancelled at the limit; the objects that are left count as failed. |

Use gRPC for a sync that can take longer. Cancelling the request or its context stops a sequential sync. A parallel sync that has started to copy runs to the end.

## Interfaces

Every server interface needs the `admin` role for replication when authentication is on ([Authentication](../configuration/auth.md)).

| Interface | Support |
|---|---|
| gRPC | All operations. The `parallel` request field has no effect. |
| REST | All operations, under `/api/v1/replication` ([Servers: API](../servers/api.md#capabilities-by-transport)). |
| QUIC | All operations, under `/replication`. `check_interval` is in seconds. A trigger takes `policy_id`, `parallel` and `worker_count` as query parameters, not as a JSON body. |
| MCP | The replication tools in [Servers: API](../servers/api.md#capabilities-by-transport). A trigger takes only `policy_id`; it cannot request a parallel sync. |
| Unix socket | Lists, reads, removes and triggers policies and reads their status. A policy added here cannot be synced, because the request has no source backend, source settings or mode. It replaces a working policy with the same ID. Add the policy over another interface. The policies it returns leave out the source backend, source settings, mode and encryption. |
| CLI | Use `--server-protocol grpc`. `--mode`, `--backend-key`, `--source-dek` and `--dest-dek` are not sent over gRPC, and `list` and `get` show an empty mode. `trigger` prints how many objects failed, but not the error of each object. Over REST and QUIC the CLI does not read or write the replication messages of the server correctly. The verbs are in [CLI usage](../cli/cli.md#replication). |

### REST

```bash
curl -X POST http://127.0.0.1:8080/api/v1/replication/policies \
  -H 'Content-Type: application/json' \
  -d '{
    "id": "to-dr",
    "source_backend": "s3",
    "source_settings": {"bucket": "data", "region": "us-east-1"},
    "source_prefix": "reports/",
    "destination_backend": "gcs",
    "destination_settings": {"bucket": "data-dr"},
    "check_interval_seconds": 3600,
    "enabled": true
  }'

curl http://127.0.0.1:8080/api/v1/replication/policies
curl http://127.0.0.1:8080/api/v1/replication/policies/to-dr
curl -X POST 'http://127.0.0.1:8080/api/v1/replication/trigger?policy_id=to-dr'
curl http://127.0.0.1:8080/api/v1/replication/status/to-dr
curl -X DELETE http://127.0.0.1:8080/api/v1/replication/policies/to-dr
```

`enabled` is `false` when omitted. For a parallel sync, send a trigger with a JSON body: `{"policy_id": "to-dr", "parallel": true, "worker_count": 8}`.

A trigger takes the policy ID from the JSON body, and from the query parameter `policy_id` when the body gives none. It runs every enabled policy only when both are empty. The server reports no error for a body it cannot decode:

- The server decodes the first JSON value of the body and ignores what follows it. `{"policy_id": "to-dr"} trailing` runs `to-dr`, also when the query parameter names another policy.
- A first value that is cut off or malformed gives no policy ID, so the query parameter selects the policy.
- A body with a value of the wrong type still gives its other values. `{"policy_id": "to-dr", "parallel": "yes"}` runs `to-dr`, one object at a time.

### Go

```go
err := objstore.Initialize(&objstore.FacadeConfig{
    BackendConfigs: map[string]objstore.BackendConfig{
        "main": {Type: "local", Settings: map[string]string{"path": "/srv/data"}},
    },
    DefaultBackend: "main",
})
if err != nil {
    return err
}

err = objstore.EnableReplication("main", &objstore.ReplicationConfig{
    PolicyFilePath:           "/srv/data/.replication-policies.json",
    Interval:                 10 * time.Minute,
    AuditLog:                 audit.NewDefaultAuditLogger(),
    AllowClientLocalBackends: true, // the policy below names a local backend
    RunInBackground:          true,
})
if err != nil {
    return err
}

manager, err := objstore.GetReplicationManager("main")
if err != nil {
    return err
}
err = manager.AddPolicy(common.ReplicationPolicy{
    ID:                  "to-replica",
    SourceBackend:       "local",
    SourceSettings:      map[string]string{"path": "/srv/data"},
    DestinationBackend:  "local",
    DestinationSettings: map[string]string{"path": "/srv/replica"},
    CheckInterval:       10 * time.Minute,
    Enabled:             true,
    ReplicationMode:     common.ReplicationModeTransparent,
})
if err != nil {
    return err
}
result, err := manager.SyncPolicy(ctx, "to-replica")
```

With `RunInBackground`, one timer syncs every enabled policy each `Interval` (5 minutes when zero or negative). The first sync runs after one `Interval`, not at start. `CheckInterval` does not change that. Set `ReplicationMode`: a sync of a policy without a mode fails.

An empty `PolicyFilePath` means `.replication-policies.json` in the working directory. The other fields of `ReplicationConfig` are `Logger` and `CredentialProvider`; without a `Logger` nothing is logged. Without a `CredentialProvider`, `s3` and `gcs` use the default credential chain of the provider, and a sync of a policy that names `azure` fails, because `azure` has no such chain.

`Syncer.SyncIncremental` replays the puts and deletes of a `replication.ChangeLog` that the application fills. It is the only sync that deletes at the destination. No manager, server or CLI verb calls it. It does not apply `source_prefix`, so record only the keys you want replicated. To react to file changes, see [Filesystem watcher](engineering.md).

### Errors

| Error | Returned when | gRPC | REST, QUIC |
|---|---|---|---|
| `common.ErrReplicationNotSupported` | Replication is not enabled on the backend | `Unimplemented` | `500` |
| `common.ErrPolicyNotFound` | No policy has the ID | `NotFound` | `404` |
| `common.ErrCredentialInSettings` | A policy to add has a credential in its settings | `InvalidArgument` | `400` |
| `replication.ErrClientLocalBackend` | A policy to add names a `local` backend that is not allowed | `InvalidArgument` | `400` |
| `common.ErrInvalidPolicy` | `AddPolicy` got an empty ID | `InvalidArgument` | `400` |
| `replication.ErrUnsupportedReplicationMode` | The mode of a synced policy is not `transparent` or `opaque` | `Internal` | `500` |
| `replication.ErrCredentialProvider` | The credential provider of a Go application failed | by the error it wraps | by the error it wraps |

Compare with `errors.Is`. A failed object is not an error of the sync: `SyncPolicy` returns a `SyncResult` with `Failed` and `Errors` set. `SyncAll` treats a policy that cannot be synced the same way: it counts one failure, adds the error with the policy ID, and goes on with the next policy.

## Encryption

A policy can carry an `encryption` block with up to three layers: `backend`, `source` and `destination`. A layer encrypts only in a Go application that sets an encrypter factory for it. The CLI and the server binaries do not set factories. To protect data replicated by a server, leave the layers disabled and use the encryption of the storage service.

An enabled layer without a factory leaves the bytes of the objects unchanged, but it still has effects. The `source` layer, in `transparent` mode, makes copies from `local` to `s3` fail ([Policy fields](#policy-fields)). The other two change the metadata of the copy:

- `destination`, in `transparent` mode, sets `encryption_algorithm` to `none` and `encryption_key_id` to an empty value on a `local` or `s3` destination. These replace the values copied from the source, so the metadata of an encrypted object no longer names its algorithm and key.
- `backend` sets `at_rest_encryption_algorithm` and `at_rest_encryption_key_id` in the same way on a `local` destination.

A `gcs` or `azure` destination stores no custom metadata with a copy. The copy of an encrypted object there has no `encryption_algorithm` and no `encryption_key_id`, with or without a layer.

An embedding application sets the factories on the replication manager:

| Layer | Method | Applies to |
|---|---|---|
| `backend` | `SetBackendEncrypterFactory(policyID, factory)` | `local` source and destination, at rest, in both modes |
| `source` | `SetSourceEncrypterFactory(policyID, factory)` | Decrypts what is read from the source, in `transparent` mode |
| `destination` | `SetDestinationEncrypterFactory(policyID, factory)` | Encrypts what is written to the destination, in `transparent` mode |

- The layer must also have `enabled: true` in the policy.
- Call the methods after the policy is added, and again after each start. Factories are held in memory and are not saved with the policy.
- The factory chooses the key. `provider` and `default_key` in the policy are stored and shown, and do not select one.
- `opaque` mode does not apply the `source` and `destination` layers: it copies the objects as they are stored.

The factory interface is in [Encryption configuration](../encryption/engineering.md).

## Status and metrics

The status of a policy holds its ID, backends and enabled state, and these counters: objects synced, objects deleted, bytes synced, errors, sync count, last sync time and average sync duration. The counters are kept in memory and start at zero when the process starts. The Unix socket returns only the ID, the last sync time and the objects synced and failed; its `status` is always `active` and its count of pending objects always zero.

The last sync time stored in the policy moves forward when a sync finishes, even if single objects failed. Check the failed count of the result, or the error count of the status, to find failures. A sync that fails as a whole, for example because the source cannot be listed, is in neither counter of the status: check the error of the trigger.

Do not remove a policy while it is syncing. When that sync finishes, it stores an entry that holds only a last sync time under the removed ID. Remove the ID again to clear it.

A trigger answers with `success: true` (status `200` on REST and QUIC) even if objects failed. The error of each failed object is in the `errors` field of the trigger response only. The servers do not write it to their log. A Go application can set `ReplicationConfig.Logger` to log it.

## Audit log

With audit logging on ([Server configuration](../servers/README.md)), every server records the request itself. Only the gRPC server also writes a record of its own for a policy change or a trigger. No server records each replicated object.

| Server | Record of an added or removed policy, or a trigger |
|---|---|
| gRPC | `REPLICATION_POLICY_ADDED`, `REPLICATION_POLICY_REMOVED` or `REPLICATION_SYNC_TRIGGERED`, with the policy ID in `key`. When the operation fails: `REPLICATION_POLICY_ADD_FAILED`, `REPLICATION_POLICY_REMOVE_FAILED` or `REPLICATION_SYNC_FAILED`. The ID is empty for a trigger of all policies. A request refused before the operation starts, for example one without a policy ID, has only the record of the request. |
| REST | The record of the request only. Its event type is `OBJECT_CREATED` for a new policy and for a trigger, and `OBJECT_DELETED` for a removed policy. |
| QUIC, Unix socket | The record of the request only. |
| MCP | Records of the request only. They do not name the tool that was called. |

To monitor replication on REST, match the `action` field, which holds the method and the path, and check `result`:

| Operation | `action` |
|---|---|
| Add a policy | `POST /replication/policies` |
| Remove a policy | `DELETE /replication/policies/{id}` |
| Trigger | `POST /replication/trigger` |

A request to a path with the prefix `/api/v1` has that prefix in `action` too. The REST record holds the policy ID only in the path of a removal. The records of all servers are described in [Audit architecture](../audit/architecture.md).

A Go application that sets `ReplicationConfig.AuditLog` gets one event per object:

| Event | Written when |
|---|---|
| `replication_success` | An object was copied. |
| `replication_failed` | Writing to the destination failed. A failed read is in the sync result only. |
| `replication_delete` | `SyncIncremental` deleted an object at the destination. |

## Troubleshooting

| Symptom | Cause and action |
|---|---|
| Replication is reported as not supported | The server has no `-path`, its policy file did not load, or it uses the `memory` backend. Read the start log. A policy file with a `local` policy loads only with `-replication-allow-client-local-backends`. |
| Adding a policy fails: "client-supplied filesystem backends are disabled" | The policy names a `local` backend. Start the server with `-replication-allow-client-local-backends`. |
| Policies exist but nothing is copied | The servers do not sync on a schedule. Trigger the policy. |
| Adding a policy over REST fails: "check_interval_seconds must be positive", or a missing field error | Send `check_interval_seconds`. The CLI does not send it over REST; use `--server-protocol grpc`. |
| Every sync copies every object | See [Change detection](#change-detection). |
