# StorageFS: Engineering

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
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
| `Mkdir` | `os.ErrExist` when the directory exists |
| `MkdirAll` | Creates the missing parents |
| `Remove` | Removes a file and its metadata. For a directory it removes the marker and metadata without checking that the directory is empty. |
| `Rename` | Needs stored metadata. For a directory it moves the marker and metadata, not the files inside. |
| `Stat` | Without stored metadata: size 0, the current time, and mode 0644 (0755 for a directory) |
| `Chmod`, `Chtimes` | Need stored metadata. `Chtimes` ignores the access time. |
| `Chown` | Always `os.ErrInvalid` |
| `File.Sync` | Stores the buffer and metadata, and leaves the file open |
| `File.Readdir(n)` | With `n > 0`, returns `io.EOF` together with the last page |

## Error semantics

| Error | Returned when |
|---|---|
| `os.ErrNotExist` | `Remove`, `Rename` or `Stat` of a missing path |
| `os.ErrPermission` | The handle was not opened for that operation |
| `fs.ErrClosed` | The handle is closed |
| `ErrIsDirectory`, `ErrNotDirectory` | A file call on a directory, or a directory call on a file |
| `ErrInvalidWhence`, `ErrNegativeOffset` | A bad `Seek` |

## Known gaps

- `RemoveAll` finds its keys through a method that only the test storage in this package has. On every real backend it removes nothing and returns `nil`.
- A missing object is recognized only as `os.ErrNotExist` or by the exact text `key not found`. A backend that wraps `common.ErrKeyNotFound` with the key does not match, so `Open` returns that error instead of `os.ErrNotExist`, and `Create` of a new file fails. `OpenFile` with `O_WRONLY|O_CREATE|O_TRUNC` does not read first and is not affected.
- A write-only open that keeps the content (`O_APPEND`, or `O_CREATE` without `O_TRUNC`) treats every failed read as an empty file. `Close` then overwrites the object.
- Directory reads make one `ListWithOptions` call and ignore its next-page token, so they return one page. The `azure` backend ignores the delimiter, so subdirectories are missing there.
- `Open` recognizes a directory only by its `.dir` marker. The root has no marker unless one is created.
- Reading the root lists the prefix `.` instead of the empty prefix. It returns only names that begin with `.`, such as `.meta`, and none of the other files.
- `O_WRONLY` without `O_APPEND`, `O_CREATE` or `O_TRUNC` starts with an empty buffer and does not read the object. `Close` replaces the content, and creates the file when it is missing.
- `Remove` deletes the object first, then its metadata. When the metadata is missing and the backend reports a delete of a missing key as an error (`local`, `memory` and `gcs` do), `Remove` returns that error although the object is gone.

## Test strategy

Unit tests sit beside the code and use an in-package test storage.
