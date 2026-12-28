# C API Reference

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Complete reference for using go-objstore from C applications.

## Overview

The go-objstore C API puts, gets and deletes objects in every storage backend the library is built with. It has no list, metadata, lifecycle or archive call. The library is compiled as a shared object (.so) file that can be linked with C applications.

## Building the Library

From the project root:

```bash
make lib
```

This creates:
- `bin/libobjstore.so` - Shared library
- `examples/c_client/libobjstore.h` - C header file

The library includes every backend by default. Set `GO_BUILD_TAGS` to build fewer, for example `make lib GO_BUILD_TAGS="local awss3"`. A backend that was left out is reported as `unknown backend type`.

## Quick Start

See [examples/c_client/quick-start.md](../../examples/c_client/quick-start.md) for a 5-minute introduction.

For detailed examples, see [examples/c_client/README.md](../../examples/c_client/README.md).

## API Functions

### Version Information

#### ObjstoreVersion

```c
char* ObjstoreVersion(void);
```

Returns the library version string. The string is fixed at `go-objstore v0.1.0` and does not follow the release version. **Caller must free the returned string** using `ObjstoreFreeString()`.

**Example:**
```c
char *version = ObjstoreVersion();
printf("Version: %s\n", version);
ObjstoreFreeString(version);
```

---

### Storage Management

#### ObjstoreNewStorage

```c
int ObjstoreNewStorage(char* backendType, char** settingsKeys, char** settingsValues,
                       int settingsCount);
```

Creates a new storage backend and returns a handle.

**Parameters:**
- `backendType` - Backend type: "local", "memory", "s3", "gcs" or "azure". The archive-only backends "glacier" and "azurearchive" return an error
- `settingsKeys` - Array of configuration key strings
- `settingsValues` - Array of configuration value strings
- `settingsCount` - Number of key-value pairs. `NULL` arrays with `0` pass no settings, which is enough for "memory". `NULL` arrays with a larger count abort the process

An unknown setting is ignored without an error.

**Returns:**
- Handle ID (>= 1) on success. A handle number is never used again
- -1 on error (check `ObjstoreGetLastError()`)

**Example:**
```c
char *keys[] = {"path"};
char *values[] = {"/tmp/storage"};
int handle = ObjstoreNewStorage("local", keys, values, 1);
if (handle < 0) {
    char *err = ObjstoreGetLastError();
    fprintf(stderr, "Error: %s\n", err);
    ObjstoreFreeString(err);
}
```

A key such as `accessKey`, `secretKey`, `accountKey`, `sasToken` or
`sessionToken` in `settingsKeys` is refused. Use `ObjstoreNewStorageWithCredentials`
to pass a credential.

#### ObjstoreNewStorageWithCredentials

```c
int ObjstoreNewStorageWithCredentials(char* backendType, char** settingsKeys,
                                      char** settingsValues, int settingsCount,
                                      char* key, int keyLen,
                                      char* secret, int secretLen);
```

Like `ObjstoreNewStorage`, and additionally takes a credential as two byte
buffers with explicit lengths (not NUL-terminated strings). The library copies
each buffer into a protected-memory handle at the call boundary, builds the
backend from the handle, destroys the handle and zeroizes its own copy before
it returns. The S3 and Azure SDK clients keep their own copy in ordinary memory,
see [protected memory](../protected-memory/architecture.md).

**Parameters:**
- `backendType`, `settingsKeys`, `settingsValues`, `settingsCount` - as for `ObjstoreNewStorage`
- `key`, `keyLen` - access key (S3). `NULL` with `0` passes none
- `secret`, `secretLen` - secret key (S3) or account key in base64, as Azure shows it (Azure). `NULL` with `0` passes none

Passing neither buffer selects the SDK default credential chain, except on
Azure, which fails without the secret. S3 needs both buffers or neither. `local`, `memory`
and `gcs` ignore a credential without an error. A `NULL`
buffer with a non-zero length, or a negative length, is an error.

**Caller's duty:** the library cannot reach your buffers. Wipe them as soon as
the call returns, with `explicit_bzero` (glibc, BSD) or `SecureZeroMemory`
(Windows), never `memset`, which the compiler may remove. The library receives
the bytes as given, so any copy you made earlier is yours to wipe.

**Example:**
```c
char key[] = "AKIA...";
char secret[] = "...";
char *keys[] = {"region", "bucket"};
char *values[] = {"us-east-1", "my-bucket"};

int h = ObjstoreNewStorageWithCredentials("s3", keys, values, 2,
                                          key, (int)strlen(key),
                                          secret, (int)strlen(secret));
explicit_bzero(key, sizeof key);
explicit_bzero(secret, sizeof secret);
if (h < 0) {
    char *err = ObjstoreGetLastError();
    fprintf(stderr, "Error: %s\n", err);
    ObjstoreFreeString(err);
}
```

#### ObjstoreClose

```c
void ObjstoreClose(int handle);
```

Removes a storage handle from the library. The handle is invalid afterwards. The call also clears the last error.

**Parameters:**
- `handle` - Storage handle to close

**Example:**
```c
ObjstoreClose(handle);
```

---

### Data Operations

#### ObjstorePut

```c
int ObjstorePut(int handle, char* key, char* data, int dataLen);
```

Stores data in the storage backend. An existing object with the same key is replaced.

**Parameters:**
- `handle` - Storage handle
- `key` - Object key/path
- `data` - Data to store
- `dataLen` - Length of data in bytes. `NULL` with `0` stores an empty object. `NULL` with a larger length aborts the process

**Returns:**
- 0 on success
- -1 on error

**Example:**
```c
const char *data = "Hello, World!";
int result = ObjstorePut(handle, "greeting.txt", (char*)data, strlen(data));
if (result != 0) {
    char *err = ObjstoreGetLastError();
    fprintf(stderr, "Put failed: %s\n", err);
    ObjstoreFreeString(err);
}
```

#### ObjstoreGet

```c
int ObjstoreGet(int handle, char* key, char* buffer, int bufferSize);
```

Retrieves data from storage into a buffer.

**Parameters:**
- `handle` - Storage handle
- `key` - Object key/path
- `buffer` - Buffer to receive data
- `bufferSize` - Size of buffer in bytes. `NULL` with `0` is valid. `NULL` with a larger size can abort the process

**Returns:**
- Number of bytes read on success
- -1 on error

**Notes:**
- If the object is larger than the buffer, the call fails with `buffer too small: need N bytes, have M` and leaves the buffer as it was. Allocate `N` bytes and call again
- The library reads the whole object into memory before it checks the buffer size
- The buffer is never NUL-terminated. To use it as a string, read at most `sizeof(buffer) - 1` bytes and add the terminator

**Example:**
```c
char buffer[1024];
int bytes = ObjstoreGet(handle, "greeting.txt", buffer, sizeof(buffer) - 1);
if (bytes < 0) {
    char *err = ObjstoreGetLastError();
    fprintf(stderr, "Get failed: %s\n", err);
    ObjstoreFreeString(err);
} else {
    buffer[bytes] = '\0';
    printf("Read %d bytes: %s\n", bytes, buffer);
}
```

#### ObjstoreDelete

```c
int ObjstoreDelete(int handle, char* key);
```

Deletes an object from storage. A missing key is an error on `local`, `memory`, `gcs` and `azure`; `s3` reports success.

**Parameters:**
- `handle` - Storage handle
- `key` - Object key/path

**Returns:**
- 0 on success
- -1 on error

**Example:**
```c
int result = ObjstoreDelete(handle, "old-file.txt");
if (result != 0) {
    char *err = ObjstoreGetLastError();
    fprintf(stderr, "Delete failed: %s\n", err);
    ObjstoreFreeString(err);
}
```

---

### Error Handling

#### ObjstoreGetLastError

```c
char* ObjstoreGetLastError(void);
```

Returns the error message of the most recent operation. A successful operation clears it.

**Returns:**
- Error message string
- NULL if no error
- **Caller must free the returned string** using `ObjstoreFreeString()`

**Example:**
```c
if (result < 0) {
    char *err = ObjstoreGetLastError();
    if (err != NULL) {
        fprintf(stderr, "Error: %s\n", err);
        ObjstoreFreeString(err);
    }
}
```

The API has no error codes, only the message. These are the most common messages; a cloud backend also returns the text of its SDK:

| Message | Cause |
|---|---|
| `unknown backend type` | The name is wrong, or the backend is not in this build |
| `archive-only backend` | `glacier` or `azurearchive` |
| `path not set`, `bucket not set` | A required setting is missing |
| `accountName, accountKey, or containerName not set` | A setting or the account key is missing on `azure` |
| `accessKey not set`, `secretKey not set` | Only one of the two S3 credentials was passed |
| `setting <name>: credential supplied in settings; pass it in Credentials` | A credential is in the settings arrays |
| `invalid storage handle: N` | The handle was closed or never existed |
| `invalid length: <parameter> must not be negative, got N` | A negative length, or a `NULL` credential buffer with a length above 0 |
| `buffer too small: need N bytes, have M` | The object is larger than the buffer |
| `key not found: <key>` | No object has this key. `ObjstoreDelete` on `gcs` and `azure` returns the text of the SDK instead |
| `validation error on field 'key': ...` | The key is empty, absolute, contains `..` or breaks another key rule |

---

### Memory Management

#### ObjstoreFreeString

```c
void ObjstoreFreeString(char* str);
```

Frees a string allocated by the library.

**Parameters:**
- `str` - String to free (from `ObjstoreVersion()` or `ObjstoreGetLastError()`)

**Example:**
```c
char *version = ObjstoreVersion();
printf("%s\n", version);
ObjstoreFreeString(version);
```

---

## Backend Configuration

### Local Storage

```c
char *keys[] = {"path"};
char *values[] = {"/var/data"};
int h = ObjstoreNewStorage("local", keys, values, 1);
```

**Configuration:**
- `path` - Directory path for local storage (required). It is created when it does not exist

The backend writes a log line to standard error for each successful put, get and delete and for each unexpected failure. A missing key or a refused key is not logged.

Leave the `runLifecycle` setting off, which is the default. The C API cannot add a policy, but with the default `memory` lifecycle manager `true` still starts a background worker. Every hour it removes the multipart uploads under `path` that are past their expiry. `ObjstoreClose()` does not stop the worker: it runs until the process ends.

### Memory

```c
int h = ObjstoreNewStorage("memory", NULL, NULL, 0);
```

It has no settings to pass. Each handle has its own empty store. The objects are lost when the handle is closed or the process ends.

### Amazon S3

```c
char *keys[] = {"region", "bucket"};
char *values[] = {"us-east-1", "my-bucket"};
int h = ObjstoreNewStorage("s3", keys, values, 2);
```

**Configuration:**
- `bucket` - S3 bucket name (required)
- `region` - AWS region (e.g., "us-east-1"). Required unless `AWS_REGION` is set. `AWS_DEFAULT_REGION` and `~/.aws/config` are read only with `AWS_SDK_LOAD_CONFIG=1`. A missing region is not reported here but by the first operation, as `MissingRegion`
- `endpoint` - URL of an S3-compatible service. Default: Amazon S3
- `forcePathStyle` - "true" for path-style requests. Default off, read only with `endpoint`

**Credentials:**
Pass the access key and secret key to `ObjstoreNewStorageWithCredentials` (see
above). When none is passed, the AWS SDK credential chain applies:
1. Environment variables (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`)
2. Web identity token (`AWS_WEB_IDENTITY_TOKEN_FILE` with `AWS_ROLE_ARN`)
3. AWS credentials file (`~/.aws/credentials`)
4. IAM role of the container or the EC2 instance

Missing credentials are not reported here but by the first operation, as `NoCredentialProviders`.

### Google Cloud Storage

```c
char *keys[] = {"bucket"};
char *values[] = {"my-gcs-bucket"};
int h = ObjstoreNewStorage("gcs", keys, values, 1);
```

**Configuration:**
- `bucket` - GCS bucket name (required)

**Credentials:**
Uses Google Application Default Credentials:
1. `GOOGLE_APPLICATION_CREDENTIALS` environment variable
2. gcloud CLI credentials
3. Compute Engine service account

`ObjstoreNewStorage` fails when it finds none of them.

### Azure Blob Storage

```c
char *keys[] = {"accountName", "containerName"};
char *values[] = {"myaccount", "mycontainer"};
char secret[] = "..."; // storage account key
int h = ObjstoreNewStorageWithCredentials("azure", keys, values, 2,
                                          NULL, 0,
                                          secret, (int)strlen(secret));
```

**Configuration:**
- `accountName` - Azure storage account name (required)
- `containerName` - Blob container name (required)
- `endpoint` - Blob endpoint. Default: `https://<accountName>.blob.core.windows.net`

**Credentials:** the account key is required. A credential never travels in the settings arrays. A key such as
`accountKey`, `accessKey` or `secretKey` is rejected with an error. Pass the
account key as the `secret` of `ObjstoreNewStorageWithCredentials` (see above);
Azure reads only the secret and ignores `key`.

---

## Complete Example

```c
#include <stdio.h>
#include <string.h>
#include "libobjstore.h"

int main(void) {
    // Create storage
    char *keys[] = {"path"};
    char *values[] = {"/tmp/data"};
    int h = ObjstoreNewStorage("local", keys, values, 1);
    if (h < 0) {
        char *err = ObjstoreGetLastError();
        fprintf(stderr, "Error: %s\n", err);
        ObjstoreFreeString(err);
        return 1;
    }

    // Store data
    const char *data = "Important data";
    if (ObjstorePut(h, "file.txt", (char*)data, strlen(data)) != 0) {
        char *err = ObjstoreGetLastError();
        fprintf(stderr, "Put error: %s\n", err);
        ObjstoreFreeString(err);
        ObjstoreClose(h);
        return 1;
    }

    // Retrieve data
    char buffer[256];
    int bytes = ObjstoreGet(h, "file.txt", buffer, sizeof(buffer) - 1);
    if (bytes < 0) {
        char *err = ObjstoreGetLastError();
        fprintf(stderr, "Get error: %s\n", err);
        ObjstoreFreeString(err);
        ObjstoreClose(h);
        return 1;
    }
    buffer[bytes] = '\0';
    printf("Retrieved: %s (%d bytes)\n", buffer, bytes);

    // Cleanup
    ObjstoreDelete(h, "file.txt");
    ObjstoreClose(h);
    return 0;
}
```

## Memory Rules

**You allocate:**
- Buffers for `ObjstoreGet()`
- Configuration key/value arrays

**You must free:**
- Strings from `ObjstoreVersion()`
- Strings from `ObjstoreGetLastError()`
- Use `ObjstoreFreeString()` for both

**Library manages:**
- The storage state behind a handle. `ObjstoreClose()` drops the library's reference to it

**Limits:**
- Lengths are C `int` values, so an object can have at most 2147483647 bytes
- Put and get hold a full copy of the object in memory. There is no streaming call

## Error Handling Best Practices

1. **Always check return values**
   ```c
   if (result < 0) {
       // Handle error
   }
   ```

2. **Get error details**
   ```c
   char *err = ObjstoreGetLastError();
   if (err != NULL) {
       fprintf(stderr, "%s\n", err);
       ObjstoreFreeString(err);
   }
   ```

3. **Clean up on errors**
   ```c
   if (handle >= 0) {
       ObjstoreClose(handle);
   }
   ```

## Thread Safety

- **Handles**: Several threads can use the same handle for different keys
- **Same key**: Your application must make sure that only one thread at a time writes a given key, for example with a mutex per key; the library does not. This also holds for two handles on the same `path`. On `local`, a put writes the data and then the metadata file in two steps, so two puts of the same key at the same time can both succeed and leave the data of one with the size and ETag of the other.
- **Closing**: Do not close a handle while another thread is about to use it. The later call fails with `invalid storage handle: N`
- **Errors**: The last error is shared by the whole process, so a thread can read an error from another thread

## Compilation

### Linux

```bash
gcc -o myapp myapp.c -I/path/to/go-objstore/examples/c_client \
    -L/path/to/go-objstore/bin -lobjstore -lpthread -ldl
```

### Running

```bash
export LD_LIBRARY_PATH=/path/to/go-objstore/bin:$LD_LIBRARY_PATH
./myapp
```

## See Also

- [Quick Start Guide](../../examples/c_client/quick-start.md)
- [Detailed Examples](../../examples/c_client/README.md)
- [Storage Backends](../backends/README.md)
