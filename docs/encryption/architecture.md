# Encryption Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

go-objstore encrypts through two interfaces and implements no cipher and no key management. The application supplies both. Usage is in [Encryption Configuration](engineering.md).

## Layers

| Layer | Hook | Key identifier recorded in object metadata |
|---|---|---|
| Client side, any backend | `common.NewEncryptedStorage(storage, factory)` | `encryption_key_id`, `encryption_algorithm` |
| At rest, `local` backend | `(*local.Local).SetAtRestEncrypterFactory(factory)` | `at_rest_encryption_key_id`, `at_rest_encryption_algorithm` |
| Replication | `SetBackendEncrypterFactory`, `SetSourceEncrypterFactory`, `SetDestinationEncrypterFactory` on the replication manager, per policy | the fields of the layer it configures |

The `gcs` and `azure` backends do not store metadata given with a put, so the wrapper's key identifier is lost there. The `local` at-rest layer records its key identifier but always reads with the factory's default key. See [Rotate a key](engineering.md#rotate-a-key) before you change a key on either.

The layers are independent and can be combined.

Replication uses a factory only where the policy enables that layer (`Encryption.Backend`, `Encryption.Source` or `Encryption.Destination` with `Enabled: true`). The source and destination layers apply in `transparent` mode only, and the backend layer applies to `local` backends only. The replication manager uses a no-op encrypter for an enabled layer without a factory, which stores the data unencrypted and reports no error. The manager holds the factories in memory only, so set them again after every restart and after a policy is removed and added again. The setters return `common.ErrPolicyNotFound` for an unknown policy.

**Pass a factory for every layer that the policy enables when you call `replication.NewSyncer` or `replication.NewSyncerWithProvider`.** The constructors do not replace a nil one:

| Enabled layer | With a nil factory |
|---|---|
| `Source` or `Destination`, `transparent` mode | The constructor panics |
| `Source` or `Destination`, `opaque` mode | The layer does not apply, so no factory is needed |
| `Backend` | A `local` backend stores the data unencrypted and reports no error |

For a layer that encrypts nothing on purpose, pass `replication.NewNoopEncrypterFactory()`.

## Encrypting wrapper

`NewEncryptedStorage` returns a `common.Storage` that wraps another.

- **Put** takes the encrypter of the default key, encrypts the stream and records the algorithm and key ID in the object's custom metadata.
- **Get** reads the metadata first and takes the encrypter of the recorded key. When no key is recorded, or the metadata cannot be read, it uses the default key.
- **UpdateMetadata** keeps the stored `encryption_*` fields when it is given a non-nil `Metadata`. A nil `Metadata` goes to the wrapped storage as it is, and `local`, `memory`, `s3`, `gcs` and `azure` then clear all custom metadata, the key ID included. `Get` uses the default key for such an object, so after a key rotation an object written with an older key can no longer be read. To clear custom metadata, pass an empty `&common.Metadata{}`, never nil.
- **Archive** copies the ciphertext. The copy does not carry the key ID, so record which key it needs.
- Every other call goes to the wrapped storage unchanged.

The `local` at-rest layer decrypts on every read, so `Archive` from such a store sends plaintext to the destination.

The default key ID is read once, when the wrapper is built. A new default key needs a new wrapper. Old objects stay readable while the factory still returns their key.

The wrapper offers neither `BucketManager` nor `MultipartUploader`, because the wrapped storage would receive plaintext parts. The facade reports `ErrNotSupported` for it.

## Decisions

| Chosen | Rejected | Reason |
|---|---|---|
| Interfaces that the application implements | A cipher and key management in the library | The library depends on no key service, and the application keeps control of its keys |
| A wrapper around `common.Storage` | Encryption code in each backend | One implementation covers every backend |

Encryption by the storage provider is separate. Configure it at the provider.

## Not protected

- Object keys, sizes and metadata are neither encrypted nor authenticated by the wrapper. The size in the metadata is the size of the ciphertext.
- Integrity of the content is whatever the supplied `Encrypter` provides. Use an authenticated mode.
- Whether an object is streamed or held in memory is decided by the supplied `Encrypter`.
