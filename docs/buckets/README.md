# Buckets and Multipart Upload

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Two optional capabilities of a backend: managing buckets, and uploading one object in parts. Both are Go APIs. No server and no CLI command exposes them.

## Interfaces

Both are in `pkg/common` (`buckets.go`). A backend that has a capability implements the interface; find it with a type assertion or use the facade.

```go
type BucketManager interface {
    CreateBucket(ctx context.Context, name string) error
    DeleteBucket(ctx context.Context, name string) error
    ListBuckets(ctx context.Context) ([]BucketInfo, error)
    Bucket(ctx context.Context, name string) (Storage, error)
}

type MultipartUploader interface {
    InitiateMultipartUpload(ctx context.Context, key string, metadata *Metadata) (uploadID string, err error)
    UploadPart(ctx context.Context, key, uploadID string, partNumber int, data io.Reader, size int64) (PartInfo, error)
    CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []CompletedPart) error
    AbortMultipartUpload(ctx context.Context, key, uploadID string) error
    ListMultipartUploads(ctx context.Context, prefix string) ([]MultipartUploadInfo, error)
}
```

| Type | Fields |
|---|---|
| `BucketInfo` | `Name`, `Created` (zero when the provider does not report it; on `local` and `azure`, the time the directory or container last changed) |
| `PartInfo` | `PartNumber`, `ETag`, `Size` |
| `CompletedPart` | `PartNumber`, `ETag` |
| `MultipartUploadInfo` | `Key`, `UploadID`, `Initiated` |

## Backends

| Backend | A bucket is | Upload state is kept |
|---|---|---|
| `local` | A directory under `bucketRoot` | In files under the reserved prefix of the storage path |
| `memory` | A child store of the instance that created it | In process memory |
| `s3` | An S3 bucket | By S3 |
| `gcs` | A Cloud Storage bucket | As objects under the reserved prefix; completion composes them, 32 at a time |
| `azure` | A blob container | As a staging blob and manifest under the reserved prefix |
| `glacier`, `azurearchive` | Not supported | Not supported |

A store wrapped by `common.NewEncryptedStorage` offers neither capability. The at-rest encryption of the `local` backend works with both.

A new bucket gets the provider's defaults: `gcs` sends no location or storage class, `s3` uses the configured `region`, and `azure` creates the container without public access. Lifecycle policies are not copied to it.

## Settings

| Setting | Backends | Meaning |
|---|---|---|
| `bucketRoot` | `local` | Directory that holds the buckets. Without it, bucket calls and `factory.NewBucketManager` fail with `ErrBucketRootNotSet`. |
| `project` | `gcs` | Project that owns the buckets. Without it, creating and listing buckets and `factory.NewBucketManager` fail with `ErrProjectNotSet`. |
| `multipartExpiry` | `local`, `memory`, `s3`, `gcs`, `azure` | Positive Go duration after which an open upload counts as aborted. Default `168h`, also for an empty value. Any other value fails with `ErrInvalidArgument` when the backend is configured. |

## Rules

**Buckets**

- A name has 3 to 63 characters: lowercase letters, digits and single hyphens, with a letter or digit at each end. Anything else is `ErrInvalidBucketName`. The provider can add rules of its own.
- `CreateBucket` for a name that exists fails with `ErrBucketAlreadyExists`, also when you own the bucket. On `s3`, a name that another account holds can give the access error of S3 instead.
- `Bucket` and `DeleteBucket` for a name that does not exist fail with `ErrBucketNotFound`.
- `DeleteBucket` fails with `ErrBucketNotEmpty` while the bucket holds an object or an open upload.
- On `azure`, `DeleteBucket` checks for blobs and then deletes the container in a second call. A blob written between the two is deleted too, so stop writers first.
- `ListBuckets` returns names in sorted order: the directories in `bucketRoot` whose names follow the rule above, the buckets this `memory` instance created, or those of the S3 credentials, the `gcs` project or the `azure` account.

**Uploads**

| Limit | Constant | Value |
|---|---|---|
| Smallest part, except the last | `MinPartSize` | 5 MiB |
| Largest part | `MaxPartSize` | 5 GiB; 4000 MiB on `azure` |
| Parts in an upload | `MaxParts` | 10000 |

- Part numbers start at 1. Keep the `ETag` each `UploadPart` returns: completion needs it.
- `size` is the exact length of `data`. A different length is `ErrInvalidArgument`.
- Uploading a part number again replaces the part.
- `CompleteMultipartUpload` makes the whole object appear, never a part of it. On `local`, an error can leave the new bytes with missing or old metadata: see [Multipart Upload](../provider-multipart/README.md).
- An upload ID is valid only on the backend that issued it.
- `UploadPart` and `CompleteMultipartUpload` on an expired or aborted upload fail with `ErrUploadNotFound`. An expired upload that no call has removed yet is still listed, and `AbortMultipartUpload` still removes it. On `s3`, only completion checks the expiry; `UploadPart` still accepts a part.
- An object on `azure` holds at most 50000 blocks of 100 MiB. A larger upload is `ErrPartTooLarge`.
- On `s3`, a part from a reader that cannot seek needs an `https` endpoint. Without one it is `ErrInvalidArgument`.
- Object keys under the reserved prefix `.objstore-multipart/` are refused with `ErrInvalidArgument`.

| Error of an upload call | Cause |
|---|---|
| `ErrUploadNotFound` | The upload ID is unknown, expired, aborted, already completed or belongs to another key |
| `ErrInvalidPartNumber` | A part number outside 1 to 10000 |
| `ErrPartTooLarge` | A part above the limit of the backend |
| `ErrPartTooSmall` | At completion: a part other than the last is below `MinPartSize` |
| `ErrInvalidPartOrder` | At completion: no parts, or part numbers that do not ascend |
| `ErrPartMismatch` | At completion: a part was not uploaded, or its `ETag` differs |

The errors are in `pkg/common`. All in this table except `ErrUploadNotFound` also match `ErrInvalidArgument`.

**Cleanup.** Call `AbortExpiredMultipartUploads` periodically. The `local` lifecycle pass also removes expired uploads; it runs in the background only with `runLifecycle` set to `true` and the `memory` lifecycle manager. A `local` store returned by `Bucket` never runs that background pass.

## Factory

Bucket management needs no bucket setting, so it has its own constructor:

```go
manager, err := factory.NewBucketManager("s3", map[string]string{
    "region": "us-east-1",
}, common.Credentials{})
```

A name that is not registered, or not compiled in, returns `factory.ErrUnknownBackend`. A registered backend without bucket management returns `common.ErrNotSupported`. The archive-only backends `glacier` and `azurearchive` return `factory.ErrArchiveOnlyBackend`, which does not match it.

## Facade

An empty backend name selects the default backend. A backend without the capability returns `common.ErrNotSupported`.

```go
objstore.CreateBucket(ctx, backendName, bucket)
objstore.DeleteBucket(ctx, backendName, bucket)
objstore.ListBuckets(ctx, backendName)

objstore.InitiateMultipartUpload(ctx, keyRef, metadata)
objstore.UploadPart(ctx, keyRef, uploadID, partNumber, data, size)
objstore.CompleteMultipartUpload(ctx, keyRef, uploadID, parts)
objstore.AbortMultipartUpload(ctx, keyRef, uploadID)
objstore.ListMultipartUploads(ctx, backendName, prefix)
objstore.AbortExpiredMultipartUploads(ctx, backendName, olderThan)
```

`AbortExpiredMultipartUploads` returns the number of uploads it aborted and the joined errors of those it could not. `olderThan` must be positive.

```go
uploadID, err := objstore.InitiateMultipartUpload(ctx, "media:video.mp4", nil)
if err != nil {
    return err
}
part, err := objstore.UploadPart(ctx, "media:video.mp4", uploadID, 1, data, size)
if err != nil {
    return errors.Join(err, objstore.AbortMultipartUpload(ctx, "media:video.mp4", uploadID))
}
return objstore.CompleteMultipartUpload(ctx, "media:video.mp4", uploadID,
    []common.CompletedPart{{PartNumber: part.PartNumber, ETag: part.ETag}})
```
