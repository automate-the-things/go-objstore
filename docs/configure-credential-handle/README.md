# Credential Handle for Configure

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-28
> Conflicts with this document are defects. Fix them here first.

A backend takes its credential as a protected-memory handle, never as a setting:

```go
Configure(settings map[string]string, creds common.Credentials) error
```

`common.Credentials` has two handles, `Key` and `Secret`, of the go-enclave type `enclave.ByteAccess`.

```go
key, err := enclave.NewMemory(accessKey) // accessKey is wiped
if err != nil {
    return err
}
defer func() { _ = key.Destroy() }()

secret, err := enclave.NewMemory(secretKey) // secretKey is wiped
if err != nil {
    return err
}
defer func() { _ = secret.Destroy() }()

err = storage.Configure(
    map[string]string{"bucket": "my-bucket", "region": "us-east-1"},
    common.Credentials{Key: key, Secret: secret},
)
```

## Rules

- The caller owns the handles. A backend borrows them only for the length of the call and keeps neither the handle nor the bytes, so the caller can destroy them when `Configure` returns. The SDK client of `s3`, `azure` and `azurearchive` holds its own copy of the credential, which destroying the handle does not remove.
- A credential in `settings` is refused with `*common.CredentialSettingError`.
- `s3`, `azure` and `azurearchive` read the handles. They refuse one that is destroyed or empty with `*common.CredentialUnavailableError`, and do not use the SDK credential chain in its place.
- `gcs` and `glacier` ignore the handles and use the credential chain of their SDK.

The settings of each backend are in [Backends](../backends/README.md).

## Where the handle comes from

| Caller | Source of the handle |
|---|---|
| Go application | It creates the handles, as above |
| `objstore` CLI | Its configuration, which holds the key and the secret in handles |
| Servers, archive `destination_settings` | `factory.NewArchiverFromWireOpts` moves the keys of the request into handles and destroys them when the call ends |
| C library | `ObjstoreNewStorageWithCredentials` does the same with the buffers it is given |
| Replication | A `replication.CredentialProvider` that the application supplies. It gives one handle per target for each sync. A policy with a credential in its settings is refused, and no credential is saved |

## Shared details

These are on the page of the protected memory itself:

| Topic | Section |
|---|---|
| Borrow, destroy and concurrent use | [Lifetime and concurrency](../protected-memory/architecture.md#lifetime-and-concurrency) |
| Destroyed handles | [Fail-closed on the credential path](../protected-memory/architecture.md#fail-closed-on-the-credential-path) |
| Copies in the SDKs and on the wire | [Residual plain-memory boundaries](../protected-memory/architecture.md#residual-plain-memory-boundaries) |
