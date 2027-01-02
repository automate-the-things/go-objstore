# StorageFS - Filesystem Abstraction

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

StorageFS provides a filesystem-like interface on top of any storage backend, allowing you to use familiar file operations with cloud storage.

## Overview

StorageFS wraps any `Storage` backend and provides a filesystem interface similar to the standard `os` package, but works with object storage backends like S3, GCS, and Azure.

## Features

- **Familiar API**: Shaped like the `os` package, with the known problems below
- **Standard file operations**: Create, Open, Read, Write, Seek
- **Directory support**: MkdirAll, Remove
- **Metadata tracking**: File size, modification time, permissions
- **Cross-backend**: Accepts any storage backend

## Known problems

These affect StorageFS on every real backend, unless the entry names one.

- **On `local`, a directory made with `Mkdir` cannot hold files.** The metadata of the directory `docs` is the file `.meta/docs`, so the metadata of `docs/a.txt` has no place. `Close` and `Sync` then return an error after they stored the content, and `Stat` reports size 0. `MkdirAll` with more than one level fails the same way. On `local`, write the file without creating its directory first; `Mkdir` for that directory then fails.
- **Creating a new file fails.** `Create`, and `OpenFile` with `os.O_RDWR|os.O_CREATE`, first read the object. The backends return a wrapped "key not found" error that StorageFS does not recognize, so the call returns that error. `OpenFile` with `os.O_WRONLY|os.O_CREATE|os.O_TRUNC` skips the read.
- **`RemoveAll` deletes nothing and returns `nil`.** It cannot list keys on any real backend. To delete a tree, use the storage backend as [Delete a directory tree](#delete-a-directory-tree) shows.
- **Renaming a file fails on Amazon S3.** The `s3` backend needs a reader that can seek, and `Rename` passes it the download stream. The file keeps its old name.
- **Renaming a path to itself deletes it.** `Rename` copies the object and then deletes the old key, which is the same key. It returns `nil`.
- **Renaming a directory leaves its files behind.** `Rename` moves only the directory's marker object, so the files keep their old keys.
- **`Remove` does not refuse a directory that still has files.** It deletes the marker and leaves the files.
- **A write that keeps old content can lose it.** `OpenFile` with `os.O_WRONLY` and `os.O_APPEND`, or with `os.O_CREATE` but not `os.O_TRUNC`, requests the object first. When the backend answers that request with an error, whatever the reason, the file counts as empty and `Close` overwrites the object.
- **`os.O_WRONLY` alone replaces the file.** Without `os.O_APPEND`, `os.O_CREATE` or `os.O_TRUNC`, the file starts empty, so `Close` stores only what you wrote. It also creates a missing file.
- **Objects stored directly through the backend have no StorageFS metadata.** `Stat` reports size 0 and the current time for them. `Rename`, `Chmod` and `Chtimes` return the backend's error. When a file that StorageFS wrote is changed or deleted directly, `Stat` keeps reporting the old metadata.
- **A backend failure looks like a missing file.** `Stat`, `Remove` and `Rename` return `os.ErrNotExist` when the backend cannot answer, for example with wrong credentials or without a connection.
- **`Remove` can fail after it deletes the file.** This happens on `local`, `memory`, `gcs` and `azure` when the object has no StorageFS metadata.
- **The root directory does not list its files.** It opens only after `Mkdir(".")`, which fails on `local` once StorageFS has stored metadata. When it succeeds on `local`, every later `Close` and `Sync` of a written file fails after it stored the content. Reading it returns only names that begin with `.`.
- **Directory listings stop after the first page.** `Readdir` and `Readdirnames` return at most the first page of the backend's listing, 1000 keys by default. They also leave out files whose name ends in `.dir`. On `azure` they leave out subdirectories.
- **A directory without a marker does not open.** `Mkdir` and `MkdirAll` create the marker. A prefix that only holds objects is not a directory. On `local`, `Stat` reports such a prefix as a file of size 0.
- **A negative offset or size panics.** This applies to `ReadAt`, `WriteAt` and `Truncate`. `Seek` returns `ErrNegativeOffset`.
- **`Mkdir` does not notice a file of the same name.** On `local` it fails. On the other backends it succeeds, and the file then opens as a directory, so its content cannot be read through StorageFS until `Remove` deletes the marker.
- **`os.O_EXCL` is ignored.** An existing file is opened or replaced.

## Quick Start

```go
package main

import (
    "io"
    "log"
    "os"

    "github.com/jeremyhahn/go-objstore/pkg/common"
    "github.com/jeremyhahn/go-objstore/pkg/factory"
    "github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

func main() {
    // Create storage backend
    storage, err := factory.NewStorage("local", map[string]string{
        "path": "/tmp/mydata",
    }, common.Credentials{})
    if err != nil {
        log.Fatal(err)
    }

    // Wrap with filesystem interface
    fs := storagefs.New(storage)

    // Now use like a regular filesystem
    file, err := fs.OpenFile("docs/readme.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
    if err != nil {
        log.Fatal(err)
    }
    if _, err := file.WriteString("Hello, StorageFS!"); err != nil {
        log.Fatal(err)
    }
    // Close stores the file, so check its error
    if err := file.Close(); err != nil {
        log.Fatal(err)
    }

    // Read it back
    readFile, err := fs.Open("docs/readme.txt")
    if err != nil {
        log.Fatal(err)
    }
    defer readFile.Close()
    content, err := io.ReadAll(readFile)
    if err != nil {
        log.Fatal(err)
    }

    println(string(content)) // "Hello, StorageFS!"
}
```

## API Reference

### Creating a Filesystem

```go
fs := storagefs.New(storage)
```

### File Operations

#### Create a File

```go
file, err := fs.OpenFile("path/to/file.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
if err != nil {
    return err
}

if _, err := file.WriteString("content"); err != nil {
    return err
}
return file.Close()
```

Writes stay in memory until `Close` or `Sync`, which stores the whole file. A failed store is reported only there, so check the error. A failed `Close` still closes the handle, and the content that was not stored is lost. After a failed `Sync` the handle stays open, and you can call `Sync` again.

#### Open a File

```go
// Read-only
file, err := fs.Open("path/to/file.txt")

// Read and write an existing file
file, err := fs.OpenFile("path/to/file.txt", os.O_RDWR, 0644)
```

#### Write to File

```go
file, _ := fs.OpenFile("file.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
defer file.Close()

// Write bytes
n, err := file.Write([]byte("data"))

// Write string
n, err := file.WriteString("text")

// Write at position
n, err := file.WriteAt([]byte("data"), offset)
```

#### Read from File

```go
file, _ := fs.Open("file.txt")
defer file.Close()

// Read all
data, err := io.ReadAll(file)

// Read into buffer
buf := make([]byte, 1024)
n, err := file.Read(buf)

// Read at position
n, err := file.ReadAt(buf, offset)
```

#### Seek in File

```go
file, _ := fs.Open("file.txt")
defer file.Close()

// Seek to position
pos, err := file.Seek(100, io.SeekStart)

// Seek relative
pos, err := file.Seek(10, io.SeekCurrent)

// Seek from end
pos, err := file.Seek(-10, io.SeekEnd)
```

### Directory Operations

#### Create Directory

```go
// Create single directory
err := fs.Mkdir("mydir", 0755)

// Create directory path (like mkdir -p)
err := fs.MkdirAll("path/to/nested/dir", 0755)
```

#### Remove Files/Directories

```go
// Remove a file, or a directory marker without its contents
err := fs.Remove("file.txt")

// Remove recursively; see Known gaps in engineering.md
err := fs.RemoveAll("path/to/dir")
```

#### Delete a Directory Tree

`RemoveAll` deletes nothing on a real backend. Delete the keys through the storage backend instead. For the directory `logs` these are:

| Keys | What they hold |
|---|---|
| Everything under `logs/` | The files, and the `.dir` markers of the directory and its subdirectories |
| Everything under `.meta/logs/` | The metadata of the files and subdirectories |
| `.meta/logs` | The metadata of the directory itself |

- Delete only keys that start with the directory and a `/`. The prefix `logs` also matches `logs-old/c.txt`, which is outside the directory.
- Delete the metadata too. `Stat` reads it first and still reports a deleted file while its metadata exists.
- Refuse `.meta` and every path under it. `.meta/` holds the metadata of the whole filesystem, not a directory of it.
- Refuse a path with a backslash. On Windows the `local` backend lists `.meta\logs` as `.meta/logs`.
- Delete nothing when the key `logs` exists. Object storage can hold a regular file `logs` beside `logs/a.txt`, and an object that was not stored through `StorageFS` has no metadata that shows it.
- Read `.meta/logs` before you delete it. A regular file named `logs` has its metadata at the same key, with `isDir` false.

`removeTree` uses `encoding/json`, `slices` and `io/fs`, imported as `iofs`:

```go
// keysUnder returns every key that starts with prefix, from all pages.
func keysUnder(ctx context.Context, storage common.Storage, prefix string) ([]string, error) {
    var keys []string
    opts := &common.ListOptions{Prefix: prefix}
    for {
        page, err := storage.ListWithOptions(ctx, opts)
        if err != nil {
            return nil, err
        }
        for _, object := range page.Objects {
            keys = append(keys, object.Key)
        }
        if page.NextToken == "" {
            return keys, nil
        }
        opts.ContinueFrom = page.NextToken
    }
}

// checkDirectoryRecord returns an error unless the metadata stored at key
// describes a directory.
func checkDirectoryRecord(ctx context.Context, storage common.Storage, key string) error {
    reader, err := storage.GetWithContext(ctx, key)
    if err != nil {
        return err
    }
    var record struct {
        IsDir bool `json:"isDir"`
    }
    err = json.NewDecoder(reader).Decode(&record)
    if closeErr := reader.Close(); err == nil {
        err = closeErr
    }
    if err != nil {
        return fmt.Errorf("read metadata %q: %w", key, err)
    }
    if !record.IsDir {
        return fmt.Errorf("metadata %q belongs to a regular file", key)
    }
    return nil
}

// removeTree deletes the directory dir and everything in it.
// dir is a clean relative path such as "logs" or "path/to/dir". The function
// refuses every other path, and ".meta" with all paths under it, before it
// calls the storage. It refuses the name of a regular file before it deletes
// anything.
func removeTree(ctx context.Context, storage common.Storage, dir string) error {
    // ValidPath accepts a backslash, which separates directories on Windows
    if !iofs.ValidPath(dir) || dir == "." || strings.Contains(dir, `\`) {
        return fmt.Errorf("directory %q is not a clean relative path", dir)
    }
    if dir == ".meta" || strings.HasPrefix(dir, ".meta/") {
        return fmt.Errorf("directory %q holds the metadata of the filesystem", dir)
    }

    // The two prefixes have no "/" at the end, so they also find dir itself, and
    // neighbors such as "logs-old", which are left out here
    dataKeys, err := keysUnder(ctx, storage, dir)
    if err != nil {
        return err
    }
    // An object that was not stored through StorageFS has no metadata, so only
    // its data key shows that dir is a regular file
    if slices.Contains(dataKeys, dir) {
        return fmt.Errorf("%q is a regular file", dir)
    }
    ownKey := ".meta/" + dir
    metaKeys, err := keysUnder(ctx, storage, ownKey)
    if err != nil {
        return err
    }
    var keys []string
    for _, key := range dataKeys {
        if strings.HasPrefix(key, dir+"/") {
            keys = append(keys, key)
        }
    }
    for _, key := range metaKeys {
        if strings.HasPrefix(key, ownKey+"/") {
            keys = append(keys, key)
        }
    }
    // The directory has its own metadata only when Mkdir or MkdirAll created
    // it. A regular file named dir has its metadata at the same key
    if slices.Contains(metaKeys, ownKey) {
        if err := checkDirectoryRecord(ctx, storage, ownKey); err != nil {
            return err
        }
        keys = append(keys, ownKey)
    }

    for _, key := range keys {
        if err := storage.DeleteWithContext(ctx, key); err != nil {
            return err
        }
    }
    return nil
}
```

The deletion is not atomic. Close all files in the directory first, because `Close` stores a written file again. After an error, call the function again.

### File Information

#### Get File Stats

```go
info, err := fs.Stat("path/to/file.txt")

fmt.Println(info.Name())    // file.txt
fmt.Println(info.Size())    // file size in bytes
fmt.Println(info.Mode())    // file permissions
fmt.Println(info.ModTime()) // modification time
fmt.Println(info.IsDir())   // false
```

#### Check if File Exists

```go
if _, err := fs.Stat("file.txt"); err == nil {
    // file exists
} else if errors.Is(err, os.ErrNotExist) {
    // file doesn't exist, or the backend could not answer
}
```

#### List Directory Contents

```go
// Open directory
dir, err := fs.Open("path/to/directory")
if err != nil {
    log.Fatal(err)
}
defer dir.Close()

// Read all entries at once
entries, err := dir.Readdir(-1)
if err != nil && err != io.EOF {
    log.Fatal(err)
}

for _, entry := range entries {
    fmt.Printf("%s (dir: %v, size: %d)\n",
        entry.Name(), entry.IsDir(), entry.Size())
}
```

#### List Directory Names

```go
dir, err := fs.Open("path/to/directory")
if err != nil {
    log.Fatal(err)
}
defer dir.Close()

// Read just the names
names, err := dir.Readdirnames(-1)
if err != nil && err != io.EOF {
    log.Fatal(err)
}

for _, name := range names {
    fmt.Println(name)
}
```

#### Paginated Directory Reading

```go
dir, err := fs.Open("path/to/directory")
if err != nil {
    log.Fatal(err)
}
defer dir.Close()

// Read 10 entries at a time
for {
    entries, err := dir.Readdir(10)
    if err != nil && err != io.EOF {
        log.Fatal(err)
    }

    // Process entries
    for _, entry := range entries {
        fmt.Println(entry.Name())
    }

    // io.EOF comes together with the last page
    if err == io.EOF {
        break
    }
}
```

### File Metadata Operations

#### Change Permissions

```go
err := fs.Chmod("file.txt", 0644)
```

#### Change Modification Time

```go
newTime := time.Now()
err := fs.Chtimes("file.txt", newTime, newTime)
```

#### Rename/Move

```go
err := fs.Rename("old/path.txt", "new/path.txt")
```

### Advanced Operations

#### Truncate File

```go
file, _ := fs.OpenFile("file.txt", os.O_RDWR, 0644)
defer file.Close()

err := file.Truncate(100) // Set file size to 100 bytes
```

#### Sync to Storage

```go
file, _ := fs.OpenFile("file.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
file.WriteString("data")
err := file.Sync() // Flush to storage
file.Close()
```

## Usage with Different Backends

### Local Storage

```go
storage, _ := factory.NewStorage("local", map[string]string{
    "path": "/var/data",
}, common.Credentials{})
fs := storagefs.New(storage)
```

### S3

```go
storage, _ := factory.NewStorage("s3", map[string]string{
    "region": "us-east-1",
    "bucket": "my-bucket",
}, common.Credentials{})
fs := storagefs.New(storage)

// Use S3 like a filesystem
fs.MkdirAll("reports/2024", 0755)
file, _ := fs.OpenFile("reports/2024/summary.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
file.WriteString("Q4 Summary")
file.Close()
```

### GCS

```go
storage, _ := factory.NewStorage("gcs", map[string]string{
    "bucket": "my-gcs-bucket",
}, common.Credentials{})
fs := storagefs.New(storage)
```

### Azure

```go
storage, _ := factory.NewStorage("azure", map[string]string{
    "accountName":   "myaccount",
    "containerName": "files",
}, common.Credentials{Secret: accountKey}) // accountKey is an enclave.ByteAccess
fs := storagefs.New(storage)
```

## Implementation Details

### Directory Representation

Since object storage is flat, directories are simulated using:
- **Directory markers**: Empty `.dir` files mark directories
- **Metadata**: JSON metadata stored in `.meta/` prefix
- **Path semantics**: Paths are normalized and cleaned

### Metadata Storage

File metadata (size, permissions, modification time) is stored as JSON:
- **Location**: `.meta/{path}` in storage
- **Format**: JSON with name, size, mode, modTime, isDir

### Path Normalization

All paths are normalized:
- Leading slashes removed
- Multiple slashes collapsed
- Empty path treated as "."
- Windows backslashes converted to forward slashes

## Limitations

1. **No ownership**: Chown() returns `os.ErrInvalid`
2. **No hard links**: Not supported by object storage
3. **No symbolic links**: Not supported by object storage
4. **Permissions**: Stored but not enforced
5. **Memory**: Opening a file reads the whole object into memory, except with `os.O_WRONLY` when the old content is not kept, and a written file stays there until it is closed
6. **No cancellation**: The calls take no `context.Context`

## Performance Considerations

- `Open` fetches the whole object and its metadata, even when you read a few bytes.
- `Close` and `Sync` store the whole file and its metadata, even after a small change. A file opened with `os.O_RDWR` is stored again when nothing changed. Append reads and stores the whole object.
- Reading a directory makes one metadata request for each entry. `Readdir` with a page size repeats the listing for each page.

## Error Handling

Which calls return these errors on a real backend is in [Known gaps](engineering.md#known-gaps).

StorageFS returns some standard `os` errors. For a missing object, check the backend's error too:

```go
file, err := fs.Open("nonexistent.txt")
if errors.Is(err, os.ErrNotExist) || errors.Is(err, common.ErrKeyNotFound) {
    // Handle file not found
}

err = fs.Mkdir("existing", 0755)
if errors.Is(err, os.ErrExist) {
    // Handle already exists
}
```

## Thread Safety

A `StorageFS` and its files can be used from several goroutines when the storage backend allows it. A call that makes more than one storage request, such as `Close` or `Rename`, is not atomic. `Sync` and `Close` of a file opened for writing store the content first and the metadata second. When two handles flush the same path at the same time, the file can end with the content of one and the size, mode and time of the other. Flush one handle of a path at a time: start the next `Sync` or `Close` only after the one before it has returned. The last flush then sets both.

The `FileInfo` that `Stat` of an open file returns is not a copy. The handle keeps it, and later calls on the same handle update it: `Sync` and `Close` of a file opened for writing set its size and time, and `Truncate` and `Stat` set its size. `Write` does not change it, but the next of these calls sets the size that `Write` led to. Do not read the `FileInfo` while another goroutine uses the handle. Read the values you need first, or call `Stat` on the `StorageFS`, which returns a new `FileInfo` each time.

## Complete Example

See [examples/storagefs/main.go](../../examples/storagefs/main.go) for a program that shows some of the calls. It does not run to completion: it passes `basePath`, and the `local` backend reads `path`. Its `MkdirAll`, `Create` and `RemoveAll` calls also meet the [known problems](#known-problems).

## See Also

- [Storage Backends](../backends/README.md)
- [Architecture](architecture.md)
- [Engineering](engineering.md)
