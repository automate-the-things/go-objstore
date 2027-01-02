# Encryption Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Encrypt objects before they reach a backend. Encryption is configured in Go only: no server or CLI setting turns it on. The `encryption` block of a replication policy holds a key ID and an enabled layer, and does not turn encryption on either: the server sets no encrypter factory, so it stores that data unencrypted. Design and limits: [Encryption Architecture](architecture.md).

Whether the server stores the key IDs of a policy depends on how you add it:

| Policy added with | Key IDs |
|---|---|
| A request to the REST, gRPC or QUIC API, or the MCP tool, with an `encryption` block | Stored |
| A request over the Unix socket | Not stored: the request has no field for them |
| `objstore replication add` over `grpc` | Not stored: the CLI leaves out `--backend-key`, `--source-dek` and `--dest-dek` |
| `objstore replication add` over `rest` | Not stored: the server refuses the policy |
| `objstore replication add` over `quic` | Stored, in a policy with a wrong check interval |

To store the key IDs, send the policy to the [REST API](../replication/README.md#rest).

## Interfaces to implement

Both are in `pkg/common`.

```go
type Encrypter interface {
    Encrypt(ctx context.Context, plaintext io.Reader) (io.ReadCloser, error)
    Decrypt(ctx context.Context, ciphertext io.Reader) (io.ReadCloser, error)
    Algorithm() string
    KeyID() string
}

type EncrypterFactory interface {
    GetEncrypter(keyID string) (Encrypter, error) // empty keyID: the default key
    DefaultKeyID() string
    Close() error
}
```

`examples/encryption/kms_adapter.go` is a reference implementation of both with AES-256-GCM from the Go standard library. It holds each object in memory while encrypting or decrypting it, and its keys are random and are lost when the process ends. Load your own keys before you store data you want to keep. Its `Encrypt` returns a reader without `io.Seeker` and its `Decrypt` does not close the ciphertext reader, so change both before you use it with `s3` or at rest: see [Requirements](#requirements-for-an-implementation).

## Wrap a backend

```go
storage, err := factory.NewStorage("local", map[string]string{
    "path": "/var/lib/objstore",
}, common.Credentials{})
if err != nil {
    return err
}

encrypted := common.NewEncryptedStorage(storage, encrypterFactory)

if err := encrypted.PutWithContext(ctx, "secret.txt", reader); err != nil {
    return err
}
```

To use it through the facade, pass the wrapped storage in `FacadeConfig.Backends`.

## Encrypt at rest in the local backend

```go
store := local.New().(*local.Local)
store.SetAtRestEncrypterFactory(encrypterFactory)
```

At-rest encryption works with buckets and multipart uploads. The wrapper does not offer either. Set the factory before you open a bucket: a bucket store that is already open keeps the factory it was opened with, and without one it stores objects unencrypted.

## Existing plaintext objects

Both layers decrypt every object they read, so an object stored before encryption was turned on cannot be read through them. Read it through the unencrypted store and write it through the encrypted one.

## Rotate a key

These steps apply to the encrypting wrapper on a backend that stores the metadata given with a put, such as `s3` or `local`.

> **Do not change the default key in these two cases. Objects written with the old key can no longer be read:**
>
> - **The wrapper on `gcs` or `azure`.** A put to these backends discards the metadata that names the key, so every read uses the default key.
> - **At-rest encryption in the `local` backend.** Reads always use the default key and ignore the recorded key identifier.
>
> To change a key there, read each object through a store that uses the old key and write it through a store that uses the new one.

1. Add the new key to the factory and make it the default. Keep the old key.
2. Build a new wrapper: a wrapper reads the default key ID once, when it is built.
3. New objects use the new key. Old objects are read with the key named in their metadata.
4. To retire the old key, read and write each old object again, then remove the key.

## Requirements for an implementation

- Use an authenticated mode, such as AES-256-GCM.
- Use a fresh nonce for every object.
- Make both types safe for concurrent use.
- For the `s3` backend, return a reader from `Encrypt` that also implements `io.Seeker`. For any other reader the request is signed with the hash of an empty body, and most readers are also sent without a `Content-Length` header. S3 services can refuse either.
- For at-rest encryption, closing the reader that `Decrypt` returns must also close the ciphertext reader if it is an `io.Closer`. The `local` backend does not close the file itself.
- `GetEncrypter` returns an error for an unknown key ID. It does not fall back to another key.
- Keep key material in [protected memory](../protected-memory/architecture.md).
