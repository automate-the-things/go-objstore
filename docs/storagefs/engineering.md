# StorageFS: Engineering

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Implementation contract of `pkg/storagefs`. Design is in [architecture.md](architecture.md); usage is in [README.md](README.md).

## Files

| File | Role |
|---|---|
| `interfaces.go` | The `File` and filesystem interfaces |
| `storagefs.go` | `StorageFS`: paths, directories, metadata, rename and remove |
| `file.go` | `StorageFile`: the buffered handle |
| `fileinfo.go` | `FileInfo`, an `os.FileInfo` |
| `mock_storage.go` | The in-package test storage |

## Paths

Backslashes become `/`, the path is cleaned with `path.Clean`, and one leading `/` is removed. An empty path and `/` become `.`.

## Behavior

| Call | Behavior |
|---|---|
| `Create` | `OpenFile` with `O_RDWR`, `O_CREATE` and `O_TRUNC`, mode 0666 |
| `Mkdir` | `os.ErrExist` when the directory exists. A file of the same name is not checked: `local` returns an error for it, and on the other backends the path becomes a directory. |
| `MkdirAll` | Creates the missing parents |
| `Remove` | Removes a file and its metadata. For a directory it removes the marker and metadata without checking that the directory is empty. |
| `Rename` | Needs stored metadata. For a directory it moves the marker and metadata, not the files inside. When both paths are the same, the object is deleted and the result is `nil`. |
| `Stat` | Without stored metadata: size 0, the current time, and mode 0644 (0755 for a directory) |
| `Chmod`, `Chtimes` | Need stored metadata. `Chtimes` ignores the access time. |
| `Chown` | Always `os.ErrInvalid` |
| `File.Sync` | Stores the buffer and metadata, and leaves the file open |
| `File.Readdir(n)` | With `n > 0`, returns `io.EOF` together with the last page. With `n <= 0`, returns every remaining entry and `nil`; the next call returns `io.EOF` when there were entries. |

## Error semantics

| Error | Returned when |
|---|---|
| `os.ErrNotExist` | `Remove`, `Rename` or `Stat` of a missing path, and also when the backend fails to answer the existence check |
| `os.ErrPermission` | The handle was not opened for that operation |
| `fs.ErrClosed` | The handle is closed |
| `ErrIsDirectory`, `ErrNotDirectory` | A file call on a directory, or a directory call on a file |
| `ErrInvalidWhence`, `ErrNegativeOffset` | A bad `Seek`. `ReadAt`, `WriteAt` and `Truncate` do not check for a negative offset or size, and panic. |
| The backend's error | Every other failure, including a missing object in `Open`, `Chmod` and `Chtimes` |

## Known gaps

- The metadata key of a directory (`.meta/docs`) is also the parent path of the metadata keys below it (`.meta/docs/a.txt`). The `local` backend stores keys as files, so it cannot hold both. After `Mkdir("docs")`, `Close` of `docs/a.txt` stores the content and then fails on the metadata. `MkdirAll` of a nested path fails on its second level and leaves the first. When a file below `docs` was stored first, `Mkdir("docs")` fails and removes its marker again.
- `RemoveAll` finds its keys through a method that only the test storage in this package has. On every real backend it removes nothing and returns `nil`.
- A missing object is recognized only as `os.ErrNotExist` or by the exact text `key not found`. A backend that wraps `common.ErrKeyNotFound` with the key does not match, so `Open` returns that error instead of `os.ErrNotExist`, and `Create` of a new file fails. `OpenFile` with `O_WRONLY|O_CREATE|O_TRUNC` does not read first and is not affected.
- A write-only open that keeps the content (`O_APPEND`, or `O_CREATE` without `O_TRUNC`) treats every error of the backend's `Get` as an empty file. `Close` then overwrites the object. An error later, while the content is read, is returned.
- Directory reads make one `ListWithOptions` call and ignore its next-page token, so they return one page (1000 keys by default). They skip each key that ends in `.dir`, also when it is a file such as `notes.dir`. The `azure` backend ignores the delimiter, so subdirectories are missing there.
- `Open` recognizes a directory only by its `.dir` marker. The root has no marker unless `Mkdir(".")` creates one.
- Reading the root lists the prefix `.` instead of the empty prefix. It returns only names that begin with `.`, such as `.meta`, and none of the other files. On `local`, a `Mkdir(".")` that succeeds stores its metadata as a file named `.meta`, so no other metadata can be stored after it.
- `Rename` of a file passes the reader from `Get` to `Put`. The `s3` backend [needs a reader that can seek](../storage-interface/architecture.md#advanced-operations), so Amazon S3 refuses the copy and `Rename` returns the error. The old object stays.
- `OpenFile` does not look at `O_EXCL`.
- `O_WRONLY` without `O_APPEND`, `O_CREATE` or `O_TRUNC` starts with an empty buffer and does not read the object. `Close` replaces the content, and creates the file when it is missing.
- `Stat` answers from the stored metadata and does not check that the object is still there. It reports the old size for an object that was changed or deleted through the backend.
- `Remove`, `Rename` and `Stat` drop the error of the existence check, so an outage or a refused request looks like a missing path.
- `Remove` deletes the object first, then its metadata. When the metadata is missing and the backend reports a delete of a missing key as an error (`local`, `memory`, `gcs` and `azure` do), `Remove` returns that error although the object is gone.

## Test strategy

Unit tests sit beside the code and use an in-package test storage.
