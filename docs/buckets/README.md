# Buckets and Multipart Upload

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-28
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
| `BucketInfo` | `Name`, `Created` (zero when the provider does not report it) |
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

## Settings

| Setting | Backends | Meaning |
|---|---|---|
| `bucketRoot` | `local` | Directory that holds the buckets. Without it, bucket calls fail with `ErrBucketRootNotSet`. It must be apart from the storage path, see [Rules](#rules). |
| `project` | `gcs` | Project that owns the buckets. Without it, creating and listing fail with `ErrProjectNotSet`. |
| `multipartExpiry` | all | Go duration after which an open upload counts as aborted. Default `168h`. |

## Rules

**Buckets**

- A name has 3 to 63 characters: lowercase letters, digits and single hyphens, with a letter or digit at each end. Anything else is `ErrInvalidBucketName`. The provider can add rules of its own.
- `DeleteBucket` fails with `ErrBucketNotEmpty` while the bucket holds an object or an open upload.
- `ListBuckets` returns names in sorted order.
- On `local`, no bucket shares files with the store of the `path` setting, so no lifecycle policy of that store reaches an object in a bucket. `Configure` fails with `ErrInvalidArgument` when `bucketRoot` is `path` or below it, or when `path` is a bucket or below one. Links and relative paths are resolved first. Put the two side by side, such as `/srv/objstore/store` and `/srv/objstore/buckets`.
- On `local`, a bucket root that was removed or replaced while the store is open is opened again at the next bucket call, and checked again first. The call fails with `ErrInvalidArgument` when the new directory overlaps the store of the `path` setting, and with `ErrUnavailable` when the directory of that store was moved or replaced. Nothing is created in the store then.
- Known limit: a bucket root that is already open is not checked again while its name still leads to the same directory. If you move that directory into the store and leave a link to it under the old name, the buckets go on working there, and a lifecycle policy of the store can reach their objects. Do not move the bucket root into the store.

**Uploads**

| Limit | Constant | Value |
|---|---|---|
| Smallest part, except the last | `MinPartSize` | 5 MiB |
| Largest part | `MaxPartSize` | 5 GiB |
| Parts in an upload | `MaxParts` | 10000 |

- `size` is the exact length of `data`. A different length is `ErrInvalidArgument`.
- Uploading a part number again replaces the part.
- `CompleteMultipartUpload` makes the whole object appear, or nothing.
- An upload ID is valid only on the backend that issued it.
- An expired or aborted upload is `ErrUploadNotFound`.
- Object keys under the reserved prefix `.objstore-multipart/` are refused.

**Cleanup.** Call `AbortExpiredMultipartUploads` periodically. The `local` lifecycle pass also removes expired uploads.

## Factory

Bucket management needs no bucket setting, so it has its own constructor:

```go
manager, err := factory.NewBucketManager("s3", map[string]string{
    "region": "us-east-1",
}, common.Credentials{})
```

An archive-only backend returns an error that matches `common.ErrNotSupported`.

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
