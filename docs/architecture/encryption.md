# Encryption Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

go-objstore encrypts through two interfaces and implements no cipher and no key management. The application supplies both. Usage is in [Encryption Configuration](../configuration/encryption.md).

## Layers

| Layer | Hook | Key identifier recorded in object metadata |
|---|---|---|
| Client side, any backend | `common.NewEncryptedStorage(storage, factory)` | `encryption_key_id`, `encryption_algorithm` |
| At rest, `local` backend | `(*local.Local).SetAtRestEncrypterFactory(factory)` | `at_rest_encryption_key_id`, `at_rest_encryption_algorithm` |
| Replication | `SetBackendEncrypterFactory`, `SetSourceEncrypterFactory`, `SetDestinationEncrypterFactory` on the replication manager | the fields of the layer it configures |

The layers are independent and can be combined.

A replication layer that its policy does not enable encrypts nothing. For one that is enabled, a factory must be registered and must resolve the key that the policy names in `default_key`, or, when the policy names none, a default key that has an ID; a layer that is only read needs no ID. Without a usable key a sync is refused before it reads or writes an object, and no plaintext is written. `AddPolicy` already refuses a layer that a sync would not encrypt: the provider `noop`, source or destination encryption in opaque mode, backend encryption without a local backend, and a key that a registered factory cannot resolve.

## Encrypting wrapper

`NewEncryptedStorage` returns a `common.Storage` that wraps another.

- **Put** takes the encrypter of the default key, encrypts the stream and records the algorithm and key ID in the object's custom metadata.
- **Get** reads the metadata first and takes the encrypter of the recorded key. An object that records no key uses the default key.
- **UpdateMetadata** keeps the stored `encryption_*` fields, so a metadata change cannot orphan an object.
- **Archive** copies the ciphertext.
- Every other call goes to the wrapped storage unchanged.

The default key ID is read once, when the wrapper is built. A new default key needs a new wrapper. Old objects stay readable while the factory still returns their key.

The wrapper offers neither `BucketManager` nor `MultipartUploader`, because the wrapped storage would receive plaintext parts. The facade reports `ErrNotSupported` for it.

## At-rest encryption of the local backend

- **Put** and a completed multipart upload encrypt with the default key and record its ID and algorithm in the object's custom metadata. They replace entries of the caller with the same names.
- **Get** takes the encrypter of the recorded key. An object that records no key uses the default key. Metadata that cannot be read is an error.
- **UpdateMetadata** keeps the stored `at_rest_encryption_*` entries and ignores those of the caller.
- **Multipart parts** wait encrypted until the upload completes. The record of each part names its key, so the default key can change during an upload.

After a change of the default key, old objects stay readable while the factory still returns their key.

## Not protected

- Object keys, sizes and metadata are neither encrypted nor authenticated by the wrapper.
- Integrity of the content is whatever the supplied `Encrypter` provides. Use an authenticated mode.
- Whether an object is streamed or held in memory is decided by the supplied `Encrypter`.
