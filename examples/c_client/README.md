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

This creates `objstore.so` in `bin/` and `objstore.h` in `examples/c_client/`.

## Building the Example

From this directory:

```bash
make
```

This compiles `test_objstore.c` and links it against the shared library.

## Running the Example

```bash
make run
```

Or manually:

```bash
LD_LIBRARY_PATH=../../bin:$LD_LIBRARY_PATH ./test_objstore
```

## API Reference

### Version Information

```c
char* ObjstoreVersion(void);
```

Returns the library version string. The returned string must be freed using `ObjstoreFreeString()`.

### Error Handling

```c
char* ObjstoreGetLastError(void);
```

Returns the last error message as a string, or NULL if no error occurred. The returned string must be freed using `ObjstoreFreeString()`.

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

Creates a new storage backend. Returns a handle (>= 0) on success, or -1 on error.

Parameters:
- `backendType`: Type of backend ("local", "s3", "gcs", "azure")
- `settingsKeys`: Array of setting key strings
- `settingsValues`: Array of setting value strings
- `settingsCount`: Number of settings in the arrays

Example:
```c
char *keys[] = {"path"};
char *values[] = {"/tmp/storage"};
int handle = ObjstoreNewStorage("local", keys, values, 1);
```

#### Put Data

```c
int ObjstorePut(int handle, char* key, char* data, int dataLen);
```

Stores data in the storage backend. Returns 0 on success, -1 on error.

Parameters:
- `handle`: Storage handle from ObjstoreNewStorage
- `key`: Object key/path
- `data`: Binary data to store
- `dataLen`: Length of data in bytes

#### Get Data

```c
int ObjstoreGet(int handle, char* key, char* buffer, int bufferSize);
```

Retrieves data from the storage backend. Returns the number of bytes read on success, or -1 on error.

Parameters:
- `handle`: Storage handle
- `key`: Object key/path
- `buffer`: Buffer to store retrieved data
- `bufferSize`: Size of the buffer

Note: If the buffer is too small, the function returns -1 and sets an error.

#### Delete Data

```c
int ObjstoreDelete(int handle, char* key);
```

Deletes an object from the storage backend. Returns 0 on success, -1 on error.

Parameters:
- `handle`: Storage handle
- `key`: Object key/path to delete

#### Check Existence

```c
int ObjstoreExists(int handle, char* key);
```

Returns 1 if the object exists, 0 if it does not exist (no error is set), or -1 on error.

#### List Objects

```c
char* ObjstoreList(int handle, char* prefix, char* delimiter, char* continueFrom, int maxResults, char** nextToken);
```

Returns one page of objects as a JSON string, or NULL on error. `*nextToken` receives the token of the next page, or NULL on the last page. Pass it unchanged as `continueFrom` to read that page. Free both strings with `ObjstoreFreeString()`.

#### Metadata

```c
char* ObjstoreGetMetadata(int handle, char* key);
int ObjstoreUpdateMetadata(int handle, char* key, char* contentType, char* contentEncoding, char** customKeys, char** customValues, int customCount);
int ObjstorePutWithMetadata(int handle, char* key, char* data, int dataLen, char* contentType, char* contentEncoding, char** customKeys, char** customValues, int customCount);
```

`ObjstoreGetMetadata` returns the metadata as a JSON string, or NULL on error. Free the string with `ObjstoreFreeString()`. The other two return 0 on success, -1 on error. `ObjstoreUpdateMetadata` replaces the content type, the encoding and all custom entries; it does not merge.

#### Archive an Object

```c
int ObjstoreArchive(int handle, char* key, char* destinationType, char** settingsKeys, char** settingsValues, int settingsCount, char* credKey, int credKeyLen, char* credSecret, int credSecretLen);
```

Copies an object to a destination of type `local`, `glacier` or `azurearchive` (the last two only when built in). Returns 0 on success, -1 on error. The source object stays. Pass a credential in the two buffers, never in the settings, and wipe your buffers after the call.

See the [C API reference](../../docs/c_client/README.md) for all parameters and the full paging loop.

#### Close Storage

```c
void ObjstoreClose(int handle);
```

Closes the storage backend and releases resources. Always call this when done.

Parameters:
- `handle`: Storage handle to close

### Memory Management

```c
void ObjstoreFreeString(char* str);
```

Frees a string returned by objstore functions: from `ObjstoreVersion()`, `ObjstoreGetLastError()`, `ObjstoreList()` (the page and `*nextToken`) and `ObjstoreGetMetadata()`.

## Backend Configuration

### Local Storage

Settings:
- `path`: Base directory path for storage (required)
- `runLifecycle`: "true" to enable lifecycle management (optional)

Example:
```c
char *keys[] = {"path"};
char *values[] = {"/tmp/storage"};
int handle = ObjstoreNewStorage("local", keys, values, 1);
```

### Amazon S3

Settings:
- `region`: AWS region (required)
- `bucket`: S3 bucket name (required)
- `endpoint`: Custom endpoint URL (optional, for S3-compatible services)
- Credentials: not accepted here. The C library has no protected-memory credential channel (issue #16), so S3 uses the AWS credentials chain; a credential key in the arrays is rejected

### Google Cloud Storage

Settings:
- `bucket`: GCS bucket name (required)
- `credentialsJSON`: Service account credentials as JSON string (optional)

### Azure Blob Storage

Settings:
- `accountName`: Azure storage account name (required)
- Account key: not accepted here (issue #16); the C library has no protected-memory credential channel yet
- `containerName`: Blob container name (required)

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

1. All strings returned by objstore functions (version, errors, list pages and their next tokens, metadata) must be freed with `ObjstoreFreeString()`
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

However, concurrent operations on the same handle should be synchronized by the caller if the underlying backend requires it.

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
11. Existence check
12. Paged listing
13. Metadata (store, read, replace)
14. Archive to a second local directory

Run tests:
```bash
make run
```

## Valgrind Memory Check

To verify there are no memory leaks:

```bash
make valgrind
```

This runs the test program under valgrind with full leak checking enabled.

## Troubleshooting

### Library Not Found

If you get "error while loading shared libraries", ensure `LD_LIBRARY_PATH` is set:

```bash
export LD_LIBRARY_PATH=/path/to/go-objstore/bin:$LD_LIBRARY_PATH
./test_objstore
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

Check error messages using `ObjstoreGetLastError()` - they provide detailed information about what went wrong.

## License

Same as go-objstore project.
