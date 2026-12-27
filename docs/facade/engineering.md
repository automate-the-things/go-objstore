# Facade: Engineering

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Contract of the `pkg/objstore` facade, the entry point for applications and the only way the servers reach storage. It validates every key, routes a call to a named backend and classifies errors. Design is in [architecture.md](architecture.md).

## Initialize

```go
err := objstore.Initialize(&objstore.FacadeConfig{
    BackendConfigs: map[string]objstore.BackendConfig{
        "local": {
            Type:     "local",
            Settings: map[string]string{"path": "/var/lib/objstore"},
        },
        "cloud": {
            Type:     "s3",
            Settings: map[string]string{"bucket": "my-bucket", "region": "us-east-1"},
        },
    },
    DefaultBackend: "local",
})
```

| Field | Purpose |
|---|---|
| `BackendConfigs` | Backends the facade creates through `pkg/factory`: `Type`, `Settings` and `Credentials` ([storage backends](../backends/user.md)) |
| `Backends` | Ready `common.Storage` values, such as an encrypted wrapper. One replaces a `BackendConfigs` entry of the same name. |
| `DefaultBackend` | Backend used when a call names none. Always set it: when it is empty, the choice is arbitrary. |

`Initialize` does not check the backend names. A name that breaks the [backend name rule](#validation) can be reached only as the default backend.

`Initialize` takes effect once per process (`sync.Once`). Later calls return the first result. A failure wraps `ErrInitializationFailed`, and the facade stays uninitialized until `Reset`, which is for tests. Initialization fails for a nil config, no backends, a backend that cannot be created, or a default backend that is not registered.

## Name a backend

Object calls take a key reference, split at the first colon:

| Reference | Backend | Key |
|---|---|---|
| `logs/app.log` | default | `logs/app.log` |
| `cloud:logs/app.log` | `cloud` | `logs/app.log` |

Calls that act on a backend rather than one object take the backend name as an argument; the empty string is the default backend.

## Functions

| Group | Functions |
|---|---|
| Objects | `Put`, `PutWithContext`, `PutWithMetadata`, `Get`, `GetWithContext`, `Delete`, `DeleteWithContext`, `Exists` |
| Metadata | `GetMetadata`, `UpdateMetadata` |
| Listing | `List`, `ListWithContext`, `ListWithOptions` |
| Archive and lifecycle | `Archive`, `AddPolicy`, `RemovePolicy`, `GetPolicies` ([lifecycle](../lifecycle/user.md)) |
| Buckets and multipart | See [Buckets and Multipart Upload](../buckets/README.md#facade) |
| Replication | `EnableReplication`, `GetReplicationManager` ([replication](../replication/README.md)) |
| Facade | `Initialize`, `IsInitialized`, `Reset`, `Backend`, `DefaultBackend`, `Backends` |

`Put`, `Get`, `Delete` and `List` take a plain key or prefix on the default backend; a `backend:key` reference fails there as an invalid key. `ListWithOptions(ctx, backendName, *common.ListOptions)` and the policy functions take a backend name. `GetReplicationManager` and `EnableReplication` need a backend that supports replication: `local`, `s3`, `gcs` or `azure`.

```go
if err := objstore.PutWithContext(ctx, "cloud:reports/q1.pdf", file); err != nil {
    return err
}

reader, err := objstore.GetWithContext(ctx, "cloud:reports/q1.pdf")
if err != nil {
    return err
}
defer func() { _ = reader.Close() }()
```

## Validation

| Input | Limit |
|---|---|
| Object key | 1024 bytes; letters, digits, `-`, `_`, `.` and `/`; no path traversal or absolute path |
| Backend name | 64 characters: lowercase letters, digits, hyphen |
| Metadata | 100 entries; key 256 bytes, value 2048 bytes |

The facade passes reserved names on, and the backend refuses them: keys ending in `.metadata.json`, names starting with `.tmp-`, `.lifecycle-policies.json`, `.replication-policies.json`, and the prefix `.objstore-multipart/`.

Keys, prefixes, backend names and metadata are validated before the backend is called; metadata `Custom` values go through `common.ValidateMetadata`. The facade does not check these:

- `InitiateMultipartUpload`: the metadata. The backend checks it, and its error lacks the `invalid metadata` text.
- `ListWithOptions`: `Delimiter` and `ContinueFrom`.
- `AddPolicy`: the policy's ID, action and retention. The backend may ([policy validation](../lifecycle/README.md#policy-validation)).
- `RemovePolicy`: the policy ID.
- `EnableReplication`: the replication settings.

## Invariants

- The facade guards its backend map with a read-write mutex and is safe for concurrent use.
- `Get` returns an `io.ReadCloser` the caller must close.

## Error semantics

| Error | Returned when |
|---|---|
| `ErrNotInitialized` | A call before `Initialize`. |
| `ErrInitializationFailed` | `Initialize` failed (wraps the cause). Later `Initialize` calls return the same error; other calls return `ErrNotInitialized`. |
| `ErrNoDefaultBackend` | No default backend is set. A successful `Initialize` always sets one. |
| `ErrBackendNotFound` | A named backend is not registered (wrapped, so test with `errors.Is`). |
| `common.ErrReplicationNotSupported` | `GetReplicationManager` on a backend without replication support, or before `EnableReplication`. |
| Wrapped validation errors (`invalid key`, `invalid key reference`, `invalid prefix`, `invalid policy prefix`, `invalid backend name`, `invalid metadata`) | Input rejected before the backend is called. They match `common.ErrInvalidArgument`. |
| `backend does not support setting replication manager` | `EnableReplication` on a backend without replication support. The error has no sentinel. |
| `failed to create replication manager` (wraps the cause) | `EnableReplication` cannot read or load the policy file. A missing file is not an error. |

Input is validated first, so an invalid key fails with its validation error also before `Initialize`. The prefixes of `ListWithOptions` and `AddPolicy` are the exception: they are checked after the backend is found.

Match backend errors with `errors.Is` and the sentinels in `pkg/common`. A failure without a sentinel, such as access denied, is the underlying error; the backends differ in some cases ([Error handling](../storage-interface/architecture.md#error-handling)).

## Configuration

Backend `Settings` keys per type: [Storage backends](../backends/user.md#settings). 
`EnableReplication` takes a `ReplicationConfig`; nil means all defaults:

| Field | Default |
|---|---|
| `PolicyFilePath` | `.replication-policies.json` in the working directory. Give each backend its own file: two managers on one file overwrite each other's policies. |
| `Interval` | 5 minutes, also for 0. A negative value panics when the sync loop starts. |
| `Logger`, `AuditLog` | No-op |
| `CredentialProvider` | None: `s3` and `gcs` use the default credential chain of the provider. `azure` has no such chain: a policy that names it needs a `replication.CredentialProvider` that supplies the account key. |
| `AllowClientLocalBackends` | `false`: a policy whose source or destination takes a filesystem path, such as `local`, fails with `replication.ErrClientLocalBackend` |
| `RunInBackground` | `false`: start each sync yourself. When `true`, the sync loop runs until the process ends; `Reset` does not stop it, and neither does a second `EnableReplication` on the backend, which replaces the manager. |

## Test strategy

Unit tests sit beside the code in `pkg/objstore`; `facade_integration_test.go` drives the facade over `local` backends. In the `Makefile`, `test-servers` covers the servers and `integration-test-cli` the CLI; both need Docker. Call `Reset` between tests.

## Observability

The facade does not log. Server transports emit audit records; replication takes the caller's `adapters.Logger` and `auditlog.AuditLogger` (package `pkg/auditlog`).
