# StorageFS: Architecture

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

StorageFS (`pkg/storagefs`) puts a filesystem API, shaped like Go's `os` package, on any `common.Storage`. Read the [known gaps](engineering.md#known-gaps) before you use it in place of `os`.

## Shape

`storagefs.New(storage)` returns a `StorageFS`. It has the filesystem calls (`Create`, `Open`, `OpenFile`, `Mkdir`, `MkdirAll`, `Remove`, `RemoveAll`, `Rename`, `Stat`, `Chmod`, `Chtimes`, `Chown`, `Name`); opening returns a `File` with the main calls of an `os.File`, but not all: for example `ReadDir`, `ReadFrom` and `Chmod` are missing. The contract is in [engineering.md](engineering.md).

`Open` returns `storagefs.File`, so `StorageFS` does not satisfy the standard `fs.FS` interface.

## Layout in the store

Object storage is flat. StorageFS builds the hierarchy from three kinds of key:

| Key | Holds |
|---|---|
| `<path>` | The content of a file |
| `<path>/.dir` | An empty marker for a directory |
| `.meta/<path>` | JSON with the name, size, mode, modification time and directory flag |

On the `local` backend this layout does not work for files inside a directory made with `Mkdir`: see [Known gaps](engineering.md#known-gaps).

There is no root prefix: two StorageFS instances over one backend see the same files.

## Data flow

- **Read.** Opening a file fetches the whole object into memory. Reads and seeks use that buffer.
- **Write.** Writes go to a buffer in memory. `Close` or `Sync` stores the whole object, then its metadata. These are two writes and are not atomic together.
- **Append.** The object is read, extended and stored again.
- **List.** Reading a directory lists the objects under its prefix with a `/` delimiter and hides markers and metadata. The root is an exception: see [Known gaps](engineering.md#known-gaps).
- **Rename.** A copy and a delete, also when both paths are the same, which deletes the object. For a directory, only the marker and its metadata move; the files keep their old keys.

Nothing is cached between file handles: each open fetches the object again.

## Concurrency

Each handle has its own buffer and position, guarded by a mutex. Handles on the same file do not see each other's unflushed writes. A flush stores the content first and the metadata second, and no lock covers both across handles: two flushes of one path at the same time can leave the content of one handle with the metadata of the other. The caller flushes one handle of a path at a time.

## Does not do

- No ownership, symbolic links, hard links or file locks. Permission bits are stored, not enforced.
- No change notifications.
- No partial read of an object, and no spill to disk: a file must fit in memory.
