# Encryption Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Encrypt objects before they reach a backend. Encryption is configured in Go only: no server or CLI setting turns it on. Design and limits: [Encryption Architecture](../architecture/encryption.md).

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

`examples/encryption/kms_adapter.go` is a reference implementation of both with AES-256-GCM from the Go standard library. It holds each object in memory while encrypting it.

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

At-rest encryption works with buckets and multipart uploads. The wrapper does not offer either.

## Rotate a key

1. Add the new key to the factory and make it the default. Keep the old key.
2. Build a new wrapper: a wrapper reads the default key ID once, when it is built.
3. New objects use the new key. Old objects are read with the key named in their metadata.
4. To retire the old key, read and write each old object again, then remove the key.

## Requirements for an implementation

- Use an authenticated mode, such as AES-256-GCM.
- Use a fresh nonce for every object.
- `GetEncrypter` returns an error for an unknown key ID. It does not fall back to another key.
- Keep key material in [protected memory](../architecture/protected-memory.md).
