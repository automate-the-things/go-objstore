# StorageFS - Filesystem Abstraction

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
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

These affect StorageFS on every real backend.

- **Creating a new file fails.** `Create`, and `OpenFile` with `os.O_RDWR|os.O_CREATE`, first read the object. The backends return a wrapped "key not found" error that StorageFS does not recognize, so the call returns that error. `OpenFile` with `os.O_WRONLY|os.O_CREATE|os.O_TRUNC` skips the read.
- **`RemoveAll` deletes nothing and returns `nil`.** It cannot list keys on any real backend. To delete a tree, list the prefix and delete each key through the storage backend.
- **Renaming a directory leaves its files behind.** `Rename` moves only the directory's marker object, so the files keep their old keys.
- **`Remove` does not refuse a directory that still has files.** It deletes the marker and leaves the files.
- **A write that keeps old content can lose it.** `OpenFile` with `os.O_WRONLY` and `os.O_APPEND`, or with `os.O_CREATE` but not `os.O_TRUNC`, reads the object first. When that read fails for any reason, the file counts as empty and `Close` overwrites the object.
- **`os.O_WRONLY` alone replaces the file.** Without `os.O_APPEND`, `os.O_CREATE` or `os.O_TRUNC`, the file starts empty, so `Close` stores only what you wrote. It also creates a missing file.
- **`Remove` can fail after it deletes the file.** This happens on `local`, `memory` and `gcs` when the object has no StorageFS metadata, for example when it was stored directly through the backend.
- **The root directory does not list its files.** Reading it returns only names that begin with `.`.
- **Directory listings stop after the first page.** `Readdir` and `Readdirnames` return at most the first page of the backend's listing. On `azure` they leave out subdirectories.
- **A directory without a marker does not open.** `Mkdir` and `MkdirAll` create the marker. A prefix that only holds objects is not a directory.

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
    file.WriteString("Hello, StorageFS!")
    file.Close()

    // Read it back
    readFile, _ := fs.Open("docs/readme.txt")
    content, _ := io.ReadAll(readFile)
    readFile.Close()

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
defer file.Close()

file.WriteString("content")
```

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
    // file doesn't exist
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
    if len(entries) == 0 {
        break
    }

    // Process entries
    for _, entry := range entries {
        fmt.Println(entry.Name())
    }

    if err == io.EOF {
        break
    }
    if err != nil {
        log.Fatal(err)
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
4. **Permissions**: Stored but not enforced by storage backends

## Performance Considerations

- Each operation may involve network I/O
- Metadata requires separate storage operations
- Use buffering for better performance
- Batch operations when possible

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

StorageFS operations are thread-safe when the underlying storage backend is thread-safe (all built-in backends are).

## Complete Example

See [examples/storagefs/main.go](../../examples/storagefs/main.go) for a program that shows most of the calls. It does not run to completion: it passes `basePath`, and the `local` backend reads `path`. Its `Create` and `RemoveAll` calls also meet the [known problems](#known-problems).

## See Also

- [Storage Backends](../backends/README.md)
- [Architecture](architecture.md)
- [Engineering](engineering.md)
