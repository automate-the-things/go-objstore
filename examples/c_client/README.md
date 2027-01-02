# go-objstore C API Client Example

This directory contains a complete example demonstrating how to use the go-objstore library from C code.

## Overview

The go-objstore library can be built as a shared object (.so) library and consumed by C programs. This example demonstrates:

- Creating storage backends
- Storing and retrieving data
- Deleting objects
- Error handling
- Binary data support
- Resource cleanup

## Building the Library

First, build the shared library from the project root:

```bash
cd /path/to/go-objstore
make lib
```

This creates `libobjstore.so` in `bin/` and `libobjstore.h` in `examples/c_client/`.

## Building the Example

From this directory:

```bash
make
```

This compiles `test_objstore.c` and `simple_example.c` and links them against the shared library.

## Running the Example

```bash
make run
```

Or manually, from this directory. The Makefile links the library as `../../bin/libobjstore.so`, so the programs do not start from another one:

```bash
./test_objstore
```

`make example` runs the shorter `simple_example`. The programs write below `/tmp`.

## API Reference

### Version Information

```c
char* ObjstoreVersion(void);
```

Returns the string `go-objstore v0.1.0`. It does not follow the release version. The returned string must be freed using `ObjstoreFreeString()`.

### Error Handling

```c
char* ObjstoreGetLastError(void);
```

Returns the error message of the most recent call, or NULL if that call succeeded: a success clears the message. The returned string must be freed using `ObjstoreFreeString()`.

### Storage Operations

#### Create Storage Backend

```c
int ObjstoreNewStorage(
    char* backendType,
    char** settingsKeys,
    char** settingsValues,
    int settingsCount
);
```

Creates a new storage backend. Returns a handle (>= 1) on success, or -1 on error.

Parameters:
- `backendType`: Type of backend ("local", "memory", "s3", "gcs", "azure"). A backend that the library was built without fails with `unknown backend type`
- `settingsKeys`: Array of setting key strings
- `settingsValues`: Array of setting value strings
- `settingsCount`: Number of settings in the arrays

Example:
```c
char *keys[] = {"path"};
char *values[] = {"/tmp/storage"};
int handle = ObjstoreNewStorage("local", keys, values, 1);
```

#### Create Storage Backend with Credentials

```c
int ObjstoreNewStorageWithCredentials(
    char* backendType,
    char** settingsKeys,
    char** settingsValues,
    int settingsCount,
    char* key,
    int keyLen,
    char* secret,
    int secretLen
);
```

Like `ObjstoreNewStorage`, and takes a credential in two byte buffers. The [API reference](../../docs/c-client/README.md#objstorenewstoragewithcredentials) has the details.

#### Put Data

```c
int ObjstorePut(int handle, char* key, char* data, int dataLen);
```

Stores data in the storage backend. Returns 0 on success, -1 on error.

Parameters:
- `handle`: Storage handle from ObjstoreNewStorage
- `key`: Object key/path
- `data`: Binary data to store. `NULL` is valid only with a `dataLen` of 0; with a larger length the process aborts
- `dataLen`: Length of data in bytes

#### Get Data

```c
int ObjstoreGet(int handle, char* key, char* buffer, int bufferSize);
```

Retrieves data from the storage backend. Returns the number of bytes read on success, or -1 on error.

Parameters:
- `handle`: Storage handle
- `key`: Object key/path
- `buffer`: Buffer to store retrieved data. `NULL` is valid only with a `bufferSize` of 0
- `bufferSize`: Size of the buffer

Note: If the buffer is too small, the function returns -1 and the error `buffer too small: need N bytes, have M`. The buffer is never NUL-terminated.

#### Delete Data

```c
int ObjstoreDelete(int handle, char* key);
```

Deletes an object from the storage backend. Returns 0 on success, -1 on error. A missing key is an error, except on `s3`, which reports success.

Parameters:
- `handle`: Storage handle
- `key`: Object key/path to delete

#### Close Storage

```c
void ObjstoreClose(int handle);
```

Removes the handle from the library. Always call this when done.

Parameters:
- `handle`: Storage handle to close

### Memory Management

```c
void ObjstoreFreeString(char* str);
```

Frees a string returned by objstore functions (e.g., from `ObjstoreVersion()` or `ObjstoreGetLastError()`).

## Backend Configuration

### Local Storage

Settings:
- `path`: Base directory path for storage (required)

Example:
```c
char *keys[] = {"path"};
char *values[] = {"/tmp/storage"};
int handle = ObjstoreNewStorage("local", keys, values, 1);
```

### Amazon S3

Settings:
- `region`: AWS region (required unless `AWS_REGION` is set)
- `bucket`: S3 bucket name (required)
- `endpoint`: Custom endpoint URL (optional, for S3-compatible services)
- `forcePathStyle`: "true" for path-style requests (optional, default off, read only with `endpoint`)
- Credentials: a credential key in the arrays is rejected. Pass the access key and secret key to `ObjstoreNewStorageWithCredentials`. Without them, S3 uses the AWS credentials chain

### Google Cloud Storage

Settings:
- `bucket`: GCS bucket name (required)

Credentials come from Google Application Default Credentials.

### Azure Blob Storage

Settings:
- `accountName`: Azure storage account name (required)
- `containerName`: Blob container name (required)
- `endpoint`: Blob endpoint (optional, default `https://<accountName>.blob.core.windows.net`)
- Account key: required. Pass it as the secret of `ObjstoreNewStorageWithCredentials`; a credential key in the arrays is rejected

## Error Handling Pattern

Always check return values and retrieve error messages:

```c
int result = ObjstorePut(handle, "key", data, len);
if (result != 0) {
    char *err = ObjstoreGetLastError();
    if (err) {
        fprintf(stderr, "Error: %s\n", err);
        ObjstoreFreeString(err);
    }
    return -1;
}
```

## Memory Management

1. All strings returned by objstore functions (version, errors) must be freed with `ObjstoreFreeString()`
2. Always call `ObjstoreClose()` when done with a storage handle
3. Data buffers for Put/Get operations are managed by the caller

## Binary Data

The API fully supports binary data. The `ObjstorePut()` function accepts arbitrary binary data via the `data` parameter and `dataLen` specifies the exact number of bytes.

Example:
```c
unsigned char binary[256];
for (int i = 0; i < 256; i++) {
    binary[i] = (unsigned char)i;
}
ObjstorePut(handle, "binary.dat", (char*)binary, 256);
```

## Thread Safety

The library uses internal locking to protect the storage handle registry. Multiple threads can safely:
- Create different storage backends
- Perform operations on different handles

Several threads can also use the same handle for different keys.

Your application must make sure that only one thread at a time writes a given key, for example with a mutex per key; the library does not. This also holds for two handles on the same `path`. On `local`, a put writes the data and then the metadata file in two steps, so two puts of the same key at the same time can both succeed and leave the data of one with the size and ETag of the other.

The last error is shared by the whole process, so a thread can read an error from another thread.

## Testing

The test program includes comprehensive tests:

1. Version check
2. Storage creation
3. Put operation
4. Get operation
5. Multiple puts
6. Delete operation
7. Error handling (invalid handle)
8. Error handling (buffer too small)
9. Error handling (negative lengths)
10. Binary data handling

Run tests:
```bash
make run
```

## Valgrind Memory Check

To verify there are no memory leaks:

```bash
make valgrind
```

This runs the test program under valgrind with full leak checking enabled. It needs `valgrind` on the `PATH`. A leak does not make the target fail: read the leak summary in the output.

## Troubleshooting

### Library Not Found

If a program of this directory reports "error while loading shared libraries", build the library with `make lib` and start the program from this directory.

For your own program, linked with `-lobjstore`, set `LD_LIBRARY_PATH`:

```bash
export LD_LIBRARY_PATH=/path/to/go-objstore/bin:$LD_LIBRARY_PATH
./myapp
```

### Compilation Errors

Ensure the library is built first:
```bash
cd ../../
make lib
cd examples/c_client
make
```

### Runtime Errors

Check error messages using `ObjstoreGetLastError()` - it returns the message of the most recent call, so read it before the next call. The [API reference](../../docs/c-client/README.md#objstoregetlasterror) lists the common messages.

## License

AGPL-3.0 or a commercial license. See [LICENSE](../../LICENSE) and [LICENSE-COMMERCIAL.md](../../LICENSE-COMMERCIAL.md).
