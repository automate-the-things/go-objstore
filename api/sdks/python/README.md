# Go-ObjStore Python SDK

> **Status: NORMATIVE** · Scope: go-objstore Python SDK · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Python client for a [go-objstore](https://github.com/jeremyhahn/go-objstore) server over REST, gRPC, MCP and a Unix socket. Requires Python 3.9 or later.

## Transports

Every transport is reached through the `ObjectStoreClient` facade.

| Protocol | Class | Default address | Credentials sent |
|----------|-------|----------------|-------------|
| REST | `RestClient` | `http://localhost:8080` | `Authorization: Bearer`, `X-Tenant-ID`, custom headers |
| gRPC | `GrpcClient` | `localhost:50051` | `authorization`, `x-tenant-id`, custom metadata |
| QUIC/HTTP3 | `QuicClient` | `https://localhost:4433` | `MISSING`: the class sends HTTP/2 over TCP, and the server's QUIC listener is UDP only |
| MCP over HTTP | `McpClient` | `http://localhost:8081` | `Authorization: Bearer`, `X-Tenant-ID`, custom headers |
| Unix socket | `UnixClient` | `/tmp/objstore.sock` | none; the server reads the peer's user ID |

The server's default socket is `/var/run/objstore.sock`, so pass `socket_path` unless the server was started with `--unix-socket /tmp/objstore.sock`.

The gRPC client connects without TLS. No transport takes a client certificate.

## Installation

```bash
git clone https://github.com/jeremyhahn/go-objstore.git
pip install ./go-objstore/api/sdks/python
```

The distribution is named `go-objstore-sdk`; the import name is `objstore`.

## Quick Start

### Start a server

From a clone of this repository:

```bash
make build-server
./bin/objstore-server -path ./data
```

REST listens on port 8080 and gRPC on port 50051, both on loopback. Add `-mcp` for MCP on port 8081, `-unix -unix-socket /tmp/objstore.sock` for the Unix socket, or `-quic -quic-self-signed` for QUIC on UDP port 4433 with a self-signed certificate.

### REST Client

```python
from objstore import ObjectStoreClient, Protocol, Metadata

# Create client
client = ObjectStoreClient(
    protocol=Protocol.REST,
    base_url="http://localhost:8080"
)

# Upload an object
with client:
    # Simple upload
    response = client.put("my-key", b"my-data")
    print(f"Upload successful: {response.success}")

    # Upload with metadata
    metadata = Metadata(
        content_type="text/plain",
        custom={"author": "john", "version": "1.0"}
    )
    client.put("my-key", b"my-data", metadata=metadata)

    # Download an object
    data, metadata = client.get("my-key")
    print(f"Downloaded {len(data)} bytes")

    # Stream an object
    for chunk in client.get_stream("my-key"):
        print(f"Received {len(chunk)} bytes")

    # List objects
    result = client.list(prefix="my-", max_results=100)
    for obj in result.objects:
        print(f"Key: {obj.key}, Size: {obj.metadata.size}")

    # Check existence
    exists = client.exists("my-key")
    print(f"Object exists: {exists.exists}")

    # Get metadata only
    metadata = client.get_metadata("my-key")
    print(f"Content-Type: {metadata.content_type}")

    # Update metadata
    new_metadata = Metadata(content_type="application/json")
    client.update_metadata("my-key", new_metadata)

    # Delete an object
    response = client.delete("my-key")
    print(f"Delete successful: {response.success}")

    # Health check
    health = client.health()
    print(f"Health: {health.status}")
```

`health()` returns `HealthStatus.SERVING` over gRPC, MCP and the Unix socket. Over REST it returns `HealthStatus.UNKNOWN` for a healthy server, because the server's `healthy` is not mapped; a call that does not raise means the server answered.

The `list` call in the example needs a server with a `local`, `memory` or `s3` backend. The `gcs` and `azure` backends list keys without metadata: over REST, `list` then fails when the page has objects, and over gRPC and the Unix socket only the key is filled.

### gRPC Client

```python
from objstore import ObjectStoreClient, Protocol

# Create gRPC client
client = ObjectStoreClient(
    protocol=Protocol.GRPC,
    host="localhost",
    port=50051
)

with client:
    # Same API as REST
    client.put("my-key", b"my-data")
    data, metadata = client.get("my-key")
    client.delete("my-key")
```

### MCP (Model Context Protocol) Client

The MCP client talks to a go-objstore MCP server via HTTP POST JSON-RPC 2.0,
calling `tools/call` with `objstore_<op>` tool names.

```python
from objstore import ObjectStoreClient
from objstore.client import Protocol

client = ObjectStoreClient(
    protocol=Protocol.MCP,
    base_url="http://localhost:8081",
)

with client:
    client.put("my-key", b"my-data")
    data, _ = client.get("my-key")
    client.delete("my-key")
```

### Unix Domain Socket Client

The Unix client maintains a single persistent connection to a local Unix
socket and sends newline-delimited JSON-RPC 2.0 requests over it. The server
closes idle connections after about 30 seconds. The first call after that
raises `ConnectionError`, and the call after it reconnects. Authentication is handled server-side via OS
peer credentials; no token is required.

```python
from objstore import ObjectStoreClient
from objstore.client import Protocol

client = ObjectStoreClient(
    protocol=Protocol.UNIX,
    socket_path="/var/run/objstore.sock",
)

with client:
    client.put("my-key", b"my-data")
    data, meta = client.get("my-key")
    client.delete("my-key")
```

### Application-Layer Auth

Pass `token`, `tenant_id` and `headers` to a REST, MCP or gRPC client. The go-objstore server binaries authenticate by client certificate and do not read a bearer token, so these fields serve a proxy in front of the server, or a server that embeds its own authenticator.

```python
from objstore import ObjectStoreClient
from objstore.client import Protocol

# Bearer token + tenant ID + custom header, works for REST and MCP
client = ObjectStoreClient(
    protocol=Protocol.REST,
    base_url="http://localhost:8080",
    token="my-api-token",
    tenant_id="tenant-acme",
    headers={"X-Correlation-ID": "req-abc-123"},
)

# gRPC: same params become gRPC call metadata
grpc_client = ObjectStoreClient(
    protocol=Protocol.GRPC,
    host="localhost",
    port=50051,
    token="my-api-token",
    tenant_id="tenant-acme",
)
```

### Advanced Usage

#### Timeouts and retries

`timeout` is in seconds and defaults to 30. Over gRPC it covers the whole call, including every chunk of `get_stream`, so raise it for large objects. Over REST and MCP it limits the connection and each wait for data, not the whole transfer. Over the Unix socket it limits the connection, the send and each wait for data. REST and MCP calls make up to three attempts, one second and then two seconds apart, on any error. A call that cannot succeed, such as `get` of a missing key, therefore raises only after about three seconds. REST `get_stream` is not retried, and gRPC and Unix socket calls are not retried. A retried REST `put_stream` does not rewind the file, so it can store an object without its first part. A retried REST or MCP `put` of a file can store an empty object for the same reason. MCP `put_stream` reads the file once and is not affected. For a file that must be complete, compare the stored size, or pass bytes. `max_retries` is accepted but has no effect, and `verify_ssl` applies only to the QUIC class: REST and MCP always verify certificates.

#### Working with Large Files

```python
# Upload from a file
with open("large-file.bin", "rb") as f:
    client.put_stream("large-file", f)

# Streaming download
with open("downloaded-file.bin", "wb") as f:
    for chunk in client.get_stream("large-file"):
        f.write(chunk)
```

A key may contain only letters, digits, `-`, `_`, `.` and `/`. The full rules are in [Validation](../../../docs/facade/engineering.md#validation).

**Check every key before you pass it to the REST or QUIC client.** These clients put the key into the URL as it is, without a check, so the server can receive a different key and the call still succeeds:

- A raw `?` or `#` ends the key. `delete("report?old")` and `delete("report#1")` delete the object `report`, and a `put` overwrites it.
- The HTTP library can resolve `.` and `..` segments before it sends the request: `a/../b` then acts on `b`.
- The server decodes percent-encoded characters and then checks the key. It refuses `%3F`, `%23`, `%25` and `%20`, so encoding does not make `?`, `#`, `%` or a space usable, but it reads `%41` as `A`.

```python
import re

def check_key(key: str) -> str:
    if (
        len(key) > 1024
        or not re.fullmatch(r"[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*", key)
        or any(part in (".", "..") for part in key.split("/"))
    ):
        raise ValueError(f"invalid object key: {key!r}")
    return key

client.put(check_key("reports/2026.csv"), b"my-data")
```

The example is stricter than the server: it also refuses a `.` segment, an empty segment and a `/` at the end.

REST streams in both directions. gRPC streams downloads and buffers uploads. MCP and the Unix socket hold the whole object in memory.

#### Pagination

```python
# List with pagination
next_token = None
all_objects = []

while True:
    result = client.list(
        prefix="data/",
        max_results=100,
        continue_from=next_token
    )
    all_objects.extend(result.objects)

    if not result.truncated:
        break

    next_token = result.next_token
```

#### Hierarchical Listing

```python
# List with delimiter for directory-like structure
result = client.list(prefix="documents/", delimiter="/")

# Files in the prefix
for obj in result.objects:
    print(f"File: {obj.key}")

# Subdirectories
for prefix in result.common_prefixes:
    print(f"Directory: {prefix}")
```

The MCP client ignores `delimiter`, and its `list` returns keys only: `obj.metadata` is `None`. The MCP and Unix clients return no `common_prefixes`.

## Error Handling

The SDK provides specific exceptions for different error conditions:

```python
from objstore import ObjectStoreClient, Protocol
from objstore.exceptions import (
    ObjectNotFoundError,
    ConnectionError,
    AuthenticationError,
    AuthorizationError,
    AlreadyExistsError,
    RateLimitError,
    ValidationError,
    ServerError,
    TimeoutError
)

client = ObjectStoreClient(protocol=Protocol.REST)

try:
    data, metadata = client.get("my-key")
except ObjectNotFoundError:
    print("Object not found")
except ConnectionError:
    print("Failed to connect to server")
except AuthenticationError:
    print("Authentication failed")
except AuthorizationError:
    print("Access denied")
except AlreadyExistsError:
    print("Object already exists")
except RateLimitError:
    print("Rate limit exceeded")
except ValidationError:
    print("Invalid request")
except ServerError:
    print("Server error")
except TimeoutError:
    print("Request timed out")
```

## More operations

### Archive Operations

Copy an object to an archive backend. The server must be built with the `glacier` or `azurearchive` build tag to use that type.
The server refuses a `local` destination unless `archive.allow_client_local_destinations` is true.

```python
from objstore import ObjectStoreClient, Protocol

client = ObjectStoreClient(protocol=Protocol.REST)

with client:
    # Archive to local storage
    response = client.archive(
        "old-documents/archive.zip",
        destination_type="local",
        settings={"path": "/archive/storage"}
    )
    print(f"Archived: {response.success}")

    # Archive to Glacier
    response = client.archive(
        "backups/database.sql",
        destination_type="glacier",
        settings={
            "region": "us-east-1",
            "vaultName": "my-backup-vault"
        }
    )

    # Archive to Azure Archive Storage
    response = client.archive(
        "logs/2024/january.log",
        destination_type="azurearchive",
        settings={
            "accountName": "mystorageaccount",
            "accountKey": "...",  # required
            "containerName": "archive-container"
        }
    )
```

### Lifecycle Policies

A policy deletes or archives objects under a prefix once they are older than `retention_seconds`. The Unix client does not send `destination_type` or `destination_settings`, so add a policy with the action `archive` over another protocol.

#### Add a Lifecycle Policy

```python
from objstore import ObjectStoreClient, Protocol
from objstore.models import LifecyclePolicy

client = ObjectStoreClient(protocol=Protocol.REST)

with client:
    # Delete old logs after 30 days
    policy = LifecyclePolicy(
        id="delete-old-logs",
        prefix="logs/",
        retention_seconds=30 * 24 * 60 * 60,  # 30 days
        action="delete"
    )
    response = client.add_policy(policy)
    print(f"Policy added: {response.success}")

    # Archive old data after 90 days
    archive_policy = LifecyclePolicy(
        id="archive-old-data",
        prefix="data/",
        retention_seconds=90 * 24 * 60 * 60,  # 90 days
        action="archive",
        destination_type="glacier",
        destination_settings={"region": "us-west-2", "vaultName": "my-backup-vault"}
    )
    client.add_policy(archive_policy)
```

#### Get Policies

```python
# Get all policies
response = client.get_policies()
for policy in response.policies:
    print(f"Policy: {policy.id}")
    print(f"  Prefix: {policy.prefix}")
    print(f"  Retention: {policy.retention_seconds} seconds")
    print(f"  Action: {policy.action}")

# Get policies for specific prefix
response = client.get_policies(prefix="logs/")
```

#### Remove a Policy

```python
response = client.remove_policy("delete-old-logs")
print(f"Removed: {response.success}")
```

#### Apply Policies

The server binaries do not run policies on a schedule. Run them with:

```python
response = client.apply_policies()
print(f"Applied {response.policies_count} policies")
print(f"Processed {response.objects_processed} objects")
```

### Replication Policies

A replication policy copies objects from one backend to another. The server refuses credentials in `source_settings` and `destination_settings`. It must be built with the build tag of each backend the policy names, and it refuses a `local` backend unless `replication.allow_client_local_backends` is true.

Not every client sends every field, and a dropped field raises no error:

- `replication_mode` takes effect only over REST. The other clients do not send it.
- `encryption` is sent only over REST, and a layer encrypts only in a Go application that sets an encrypter factory for it. The server binaries do not set factories. An enabled layer without a factory leaves the bytes of the objects unchanged, but it can still change the metadata of the copy. On a `local` or `s3` destination, the destination layer, in `transparent` mode, replaces the copied `encryption_algorithm` with `none` and the copied `encryption_key_id` with an empty value. A `gcs` or `azure` destination stores no custom metadata with a copy, with or without a layer. In both cases the replica of an encrypted object no longer names its algorithm and key. Leave the layers disabled when a server runs the policy. See [Encryption](../../../docs/replication/README.md#encryption).
- `parallel` and `worker_count` take effect only over REST.
- The Unix client does not send `source_backend`, `source_settings` or `check_interval_seconds`. Add replication policies over another protocol.

#### Add a Replication Policy

```python
from objstore import ObjectStoreClient, Protocol
from objstore.models import ReplicationPolicy

client = ObjectStoreClient(protocol=Protocol.REST)

with client:
    policy = ReplicationPolicy(
        id="s3-to-gcs-replication",
        source_backend="s3",
        source_settings={
            "bucket": "my-s3-bucket",
            "region": "us-east-1"
        },
        source_prefix="data/",
        destination_backend="gcs",
        destination_settings={
            "bucket": "my-gcs-bucket",
            "project": "my-project"
        },
        check_interval_seconds=3600,  # Check every hour
        enabled=True,
        replication_mode="transparent"
    )
    response = client.add_replication_policy(policy)
    print(f"Replication policy added: {response.success}")
```

#### Get Replication Policies

```python
# Get all replication policies
response = client.get_replication_policies()
for policy in response.policies:
    print(f"Policy: {policy.id}")
    print(f"  Source: {policy.source_backend}")
    print(f"  Destination: {policy.destination_backend}")
    print(f"  Enabled: {policy.enabled}")

# Get a specific policy
policy = client.get_replication_policy("s3-to-gcs-replication")
print(f"Check interval: {policy.check_interval_seconds}s")
```

#### Trigger Replication

The server binaries do not run replication on a schedule. `check_interval_seconds` is stored, and a sync runs only when triggered:

```python
from objstore.models import TriggerReplicationOptions

# Trigger all policies
response = client.trigger_replication(TriggerReplicationOptions(policy_id=""))

# Trigger specific policy
opts = TriggerReplicationOptions(policy_id="s3-to-gcs-replication")
response = client.trigger_replication(opts)

# Parallel replication with custom workers
opts = TriggerReplicationOptions(
    policy_id="s3-to-gcs-replication",
    parallel=True,
    worker_count=8
)
response = client.trigger_replication(opts)

# Check results
result = response.result
print(f"Synced: {result.synced}")
print(f"Deleted: {result.deleted}")
print(f"Failed: {result.failed}")
print(f"Bytes: {result.bytes_total}")
print(f"Duration: {result.duration_ms}ms")
```

#### Get Replication Status

```python
response = client.get_replication_status("s3-to-gcs-replication")
status = response.status

print(f"Total objects synced: {status.total_objects_synced}")
print(f"Total objects deleted: {status.total_objects_deleted}")
print(f"Total bytes synced: {status.total_bytes_synced}")
print(f"Total errors: {status.total_errors}")
print(f"Average duration: {status.average_sync_duration_ms}ms")
print(f"Sync count: {status.sync_count}")
```

The Unix client does not return every number. `deleted` and `duration_ms` of a trigger result are always 0, and so are `total_objects_deleted`, `total_bytes_synced`, `average_sync_duration_ms` and `sync_count` of a status.

#### Remove a Replication Policy

```python
response = client.remove_replication_policy("s3-to-gcs-replication")
print(f"Removed: {response.success}")
```

## API Reference

### ObjectStoreClient

One class for every transport: `ObjectStoreClient(protocol=Protocol.REST, base_url=None, host=None, port=None, api_version="v1", timeout=30, max_retries=3, verify_ssl=True, socket_path=None, token=None, headers=None, tenant_id=None)`.

**Core Methods:**
- `put(key, data, metadata=None)` - Upload object from bytes or a binary file; over gRPC, bytes only
- `get(key)` - Download object; over MCP the returned `Metadata` is always empty, and over the Unix socket it has no size or ETag
- `get_stream(key)` - Iterate over the object in chunks
- `put_stream(key, data, metadata=None)` - Upload from bytes or a binary file
- `delete(key)` - Delete object
- `list(prefix='', delimiter='', max_results=100, continue_from=None)` - List objects
- `exists(key)` - Check existence
- `get_metadata(key)` - Get metadata; over the Unix socket without size and ETag
- `update_metadata(key, metadata)` - Update metadata
- `health()` - Health check
- `close()` - Close the connection; leaving the `with` block does this

**Archive Methods:**
- `archive(key, destination_type, settings)` - Archive object to cold storage

**Lifecycle Policy Methods:**
- `add_policy(policy)` - Add lifecycle policy
- `remove_policy(policy_id)` - Remove lifecycle policy
- `get_policies(prefix='')` - Get lifecycle policies
- `apply_policies()` - Apply all lifecycle policies

**Replication Methods:**
- `add_replication_policy(policy)` - Add replication policy
- `remove_replication_policy(policy_id)` - Remove replication policy
- `get_replication_policies()` - Get all replication policies
- `get_replication_policy(policy_id)` - Get specific replication policy
- `trigger_replication(opts)` - Trigger replication sync
- `get_replication_status(policy_id)` - Get replication status

### Models

- `Metadata` - Object metadata
- `ObjectInfo` - Object information
- `ListResponse` - List operation response
- `PutResponse` - Put operation response
- `DeleteResponse` - Delete operation response
- `ExistsResponse` - Exists operation response
- `HealthResponse` - Health check response
- `HealthStatus` - Enum: `UNKNOWN`, `SERVING` or `NOT_SERVING`
- `ArchiveResponse` - Archive operation response
- `LifecyclePolicy` - Lifecycle policy configuration
- `PolicyResponse` - Policy operation response
- `GetPoliciesResponse` - Get policies response
- `ApplyPoliciesResponse` - Apply policies response
- `ReplicationPolicy` - Replication policy configuration
- `ReplicationMode` - Enum: `TRANSPARENT` (default) or `OPAQUE`
- `EncryptionPolicy` - The `backend`, `source` and `destination` encryption of a replication policy, each an `EncryptionConfig`
- `EncryptionConfig` - `enabled` (default `False`), `provider` (default `noop`) and `default_key`
- `GetReplicationPoliciesResponse` - Get replication policies response
- `TriggerReplicationOptions` - Trigger replication options
- `TriggerReplicationResponse` - Trigger replication response; `result` is a `SyncResult`
- `GetReplicationStatusResponse` - Replication status response; `status` is a `ReplicationStatus`

### Exceptions

Import these from `objstore.exceptions`. `ConnectionError` and `TimeoutError` are SDK classes with the names of Python built-ins; `except` catches them only if you import them.

- `ObjectStoreError` - Base exception, also raised for any other status
- `ObjectNotFoundError` - Object or policy not found (404)
- `ConnectionError` - Connection failed
- `AuthenticationError` - Authentication failed (401)
- `AuthorizationError` - Access denied (403)
- `AlreadyExistsError` - Already exists (409)
- `RateLimitError` - Rate limit exceeded (429); over gRPC also a message over a size limit
- `ValidationError` - Validation error (400)
- `ServerError` - Server error (5xx)
- `TimeoutError` - Request timeout

The numbers are HTTP status codes; gRPC status codes and JSON-RPC error codes map to the same classes. When a REST or MCP response stops in the middle of the body, a timeout raises `ConnectionError`, and a broken connection can raise `requests.exceptions.ChunkedEncodingError`, which is not an `ObjectStoreError`.

## Development

Run from `api/sdks/python`. `make test` and `make integration-test` need Docker.

| Target | Action |
|---|---|
| `make install` | Install the package in editable mode, without the test and lint tools |
| `make generate-proto` | Regenerate the gRPC code from the proto file |
| `make test` | Unit tests |
| `make integration-test` | Tests against a server built from this repository |
| `make coverage` | Coverage report over all of `tests/`, run on the host without Docker; the integration tests in it need a running server |
| `make lint`, `make format` | Check and format the code on the host |

`make coverage`, `make lint` and `make format` need the tools from `pip install -r requirements-dev.txt`.

The integration tests read `OBJSTORE_REST_URL` (default `http://localhost:8080`), `OBJSTORE_GRPC_HOST` (`localhost`), `OBJSTORE_GRPC_PORT` (`50051`) and `OBJSTORE_QUIC_URL` (`https://localhost:4433`). The client itself reads no `OBJSTORE_*` variable.

## License

AGPL-3.0. See [LICENSE](../../../LICENSE).
