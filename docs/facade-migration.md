# Facade

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

`pkg/objstore` is the entry point for applications and the only way the servers reach storage. It validates every key, routes a call to a named backend and classifies errors.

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
| `BackendConfigs` | Backends the facade creates through `pkg/factory`: `Type`, `Settings` and `Credentials` ([storage backends](configuration/storage-backends.md)) |
| `Backends` | Ready `common.Storage` values, such as an encrypted wrapper. One replaces a `BackendConfigs` entry of the same name. |
| `DefaultBackend` | Backend used when a call names none. Always set it: when it is empty, the choice is arbitrary. |

`Initialize` runs once for the process. Later calls return the first result, a failure included. `Reset` clears the facade, for tests.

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
| Archive and lifecycle | `Archive`, `AddPolicy`, `RemovePolicy`, `GetPolicies` ([lifecycle](configuration/lifecycle.md)) |
| Buckets and multipart | See [Buckets and Multipart Upload](buckets/README.md#facade) |
| Replication | `EnableReplication`, `GetReplicationManager` ([replication](replication/README.md)) |
| Facade | `Initialize`, `IsInitialized`, `Reset`, `Backend`, `DefaultBackend`, `Backends` |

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
| Object key | 1024 bytes; letters, digits, `-`, `_`, `.` and `/`; no path traversal or absolute path; reserved names refused |
| Backend name | 64 characters: lowercase letters, digits, hyphen |
| Metadata | 100 entries; key 256 bytes, value 2048 bytes |

Reserved names: keys ending in `.metadata.json`, names starting with `.tmp-`, `.lifecycle-policies.json`, `.replication-policies.json`, and the prefix `.objstore-multipart/`.

## Errors

| Error | Meaning |
|---|---|
| `ErrNotInitialized` | A call came before `Initialize` |
| `ErrInitializationFailed` | Wraps the cause of a failed `Initialize` |
| `ErrNoDefaultBackend` | No backend was named and there is no default |
| `ErrBackendNotFound` | The named backend is not configured |

Backend errors match the sentinels in `pkg/common` with `errors.Is`.
