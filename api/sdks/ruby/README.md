# ObjectStore Ruby SDK

> **Status: NORMATIVE** · Scope: go-objstore Ruby SDK · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Ruby client for a [go-objstore](https://github.com/jeremyhahn/go-objstore) server over REST, gRPC, MCP and a Unix socket. Requires Ruby 2.7 or later. The Unix socket client needs Ruby 3.2 or later to report errors: on an older Ruby, most failed calls raise `NameError`, because `IO::TimeoutError` does not exist there.

## Installation

Add the gem to your Gemfile from the repository:

```ruby
gem 'objstore', git: 'https://github.com/jeremyhahn/go-objstore.git', glob: 'api/sdks/ruby/*.gemspec'
```

```bash
bundle install
```

## Quick Start

### Start a server

From a clone of this repository:

```bash
make build-server
./bin/objstore-server -path ./data
```

REST listens on port 8080 and gRPC on port 50051, both on loopback. Add `-mcp` for MCP on port 8081, `-unix -unix-socket /tmp/objstore.sock` for the Unix socket, or `-quic -quic-self-signed` for QUIC on UDP port 4433 with a self-signed certificate.

### Basic Usage

```ruby
require 'objstore'

# Create a client (defaults to REST protocol)
client = ObjectStore::Client.new

# Upload an object
response = client.put("my-file.txt", "Hello, World!")
puts "Upload successful: #{response.success?}"
puts "ETag: #{response.etag}" # nil over MCP and the Unix socket; empty over gRPC when the backend is S3, GCS or Azure

# Download an object
response = client.get("my-file.txt")
puts "Content: #{response.data}"
puts "Size: #{response.metadata.size} bytes"

# Check if object exists
if client.exists?("my-file.txt")
  puts "Object exists!"
end

# List objects
list = client.list(prefix: "my-")
list.objects.each do |obj|
  puts "  #{obj.key}"
end

# Delete an object
response = client.delete("my-file.txt")
puts "Deleted: #{response.success?}"
```

### Protocol / Transport Selection

| Protocol | Symbol | Default Port | Notes |
|----------|--------|-------------|-------|
| REST | `:rest` | 8080 | Default |
| gRPC | `:grpc` | 50051 | TLS with `use_ssl: true` |
| QUIC/HTTP3 | `:quic` | 4433 | `MISSING`: the class sends HTTP/1.1 over TCP, and the server's QUIC listener is UDP only |
| MCP (HTTP JSON-RPC) | `:mcp` | 8081 | Model Context Protocol |
| Unix socket (JSON-RPC) | `:unix` | none | Path in `socket_path`, default `/tmp/objstore.sock` |

```ruby
# REST (default)
client = ObjectStore::Client.new(protocol: :rest, port: 8080)

# gRPC
client = ObjectStore::Client.new(protocol: :grpc, port: 50051)

# MCP: HTTP POST JSON-RPC 2.0
client = ObjectStore::Client.new(protocol: :mcp, port: 8081)

# Unix domain socket: newline-delimited JSON-RPC 2.0
client = ObjectStore::Client.new(protocol: :unix, socket_path: "/var/run/objstore.sock")

# Switch transport at runtime
client.switch_protocol(:mcp, port: 8081)
client.switch_protocol(:unix)
```

The server's default socket is `/var/run/objstore.sock`, which differs from the client's default. Pass `socket_path`.

`switch_protocol` keeps the host, `use_ssl`, timeout, credentials and socket path, and takes the default port of the new protocol unless you pass `port`. After `:unix`, the host is `localhost` and `use_ssl` is false. It does not close the old connection: call `close` first.

The constructor is `ObjectStore::Client.new(protocol: :rest, host: "localhost", port: nil, use_ssl: false, timeout: 30, token: nil, headers: {}, tenant_id: nil, socket_path: "/tmp/objstore.sock")`. `timeout` is in seconds. Over gRPC it is the deadline of the whole call, a complete `get_stream` included; over MCP and the Unix socket it applies to each wait for data. REST and MCP verify certificates against the system trust store; gRPC uses the default roots of the `grpc` gem, which `GRPC_DEFAULT_SSL_ROOTS_FILE_PATH` replaces. No transport takes a client certificate. Failed calls are not retried, with two exceptions: the MCP client reconnects once when the server has closed an idle connection, and REST `get_stream` requests the object again after an error. Over the Unix socket, the first call after the server closed an idle connection raises `ObjectStore::ConnectionError`, and the call after it reconnects.

### App-Layer Authentication

When a `token`, `tenant_id`, or custom `headers` are provided they are
sent with every request. The go-objstore server binaries authenticate by client
certificate and do not read a bearer token, so these fields serve a proxy in front
of the server, or a server that embeds its own authenticator.

| Transport | Token | Tenant ID | Custom Headers |
|-----------|-------|-----------|----------------|
| REST | `Authorization: Bearer <token>` | `X-Tenant-ID` | HTTP headers |
| MCP | `Authorization: Bearer <token>` | `X-Tenant-ID` | HTTP headers |
| gRPC | `authorization` metadata | `x-tenant-id` metadata | gRPC metadata |
| Unix | none; the server reads the peer's user ID | none | none |

```ruby
# All three auth params may be combined
client = ObjectStore::Client.new(
  protocol: :rest,
  host: "objstore.example.com",
  port: 8080,
  use_ssl: true,
  timeout: 60,
  token: "my-bearer-token",
  tenant_id: "acme",
  headers: { "X-Request-Source" => "ruby-sdk" }
)
```

## API Reference

### Streaming Operations

`get_stream` over REST and gRPC passes chunks to the block as they arrive. `put_stream` on every transport, and `get_stream` over MCP and the Unix socket, hold the whole object in memory.

The server limits the size of an upload:

| Transport | Default limit | A larger upload raises |
|---|---|---|
| REST | 100 MiB, no server flag | `ObjectStore::ValidationError` |
| gRPC | 32 MiB for the whole message, `-grpc-max-recv-msg-size` on the server | `ObjectStore::RateLimitError` |
| MCP | 100 MiB of JSON, about 75 MiB of data because of the base64 encoding | an `ObjectStore::Error` |
| Unix | 10 MiB of JSON, about 7.5 MiB of data | `ObjectStore::ConnectionError` |

The server also ends a REST or MCP request that takes more than 60 seconds to read or to answer, whatever `timeout` is.

When REST `get_stream` fails part way, it requests the object again and passes it to the block from the start, so the block can receive data twice. An error that the block itself raises has the same effect. The body of an error response also reaches the block. Compare the received size with the returned metadata. Over MCP and the Unix socket an error that the block raises arrives as `ObjectStore::ConnectionError`. Over MCP and the Unix socket the block gets the whole object as one chunk, and the returned metadata has no size. Over MCP, `get_metadata` returns the size. Over the Unix socket it does not, and `size` is `nil`: count the bytes received, or use a size that you already know.

#### Streaming Upload

```ruby
# Upload from file
File.open("large_video.mp4", "rb") do |file|
  response = client.put_stream(
    "videos/large_video.mp4",
    file,
    metadata: ObjectStore::Models::Metadata.new(content_type: "video/mp4")
  )
  puts "Uploaded with ETag: #{response.etag}"
end

# Upload from StringIO
require 'stringio'
io = StringIO.new("Large text content...")
client.put_stream("documents/large.txt", io)

# Custom chunk size for reading
File.open("huge_file.bin", "rb") do |file|
  client.put_stream("huge_file.bin", file, chunk_size: 65536)  # 64 KB chunks, default 8192
end
```

#### Streaming Download

```ruby
# Download to file
File.open("output.mp4", "wb") do |file|
  metadata = client.get_stream("videos/large_video.mp4") do |chunk|
    file.write(chunk)
  end
  puts "Downloaded #{file.pos} bytes"
end

# Process chunks without saving to disk
total_size = 0
client.get_stream("videos/large_video.mp4") do |chunk|
  total_size += chunk.bytesize
  # Process chunk (e.g., compute hash, analyze content, etc.)
end
puts "Total size: #{total_size} bytes"

# Progress tracking. The size is nil over the Unix socket: the example then
# shows the bytes received.
downloaded = 0
expected_size = client.get_metadata("videos/large_video.mp4").metadata.size

client.get_stream("videos/large_video.mp4") do |chunk|
  downloaded += chunk.bytesize
  if expected_size&.positive?
    puts "Progress: #{(downloaded.to_f / expected_size * 100).to_i}%"
  else
    puts "Received: #{downloaded} bytes"
  end
end
```

### Object Operations

The client checks only that a key is not blank: `nil`, an empty string or a string of whitespace raises `ArgumentError`, and nothing is sent. It sends every other key as you give it.

The server allows at most 1024 bytes and only the characters `a-z`, `A-Z`, `0-9`, `-`, `_`, `.` and `/` in a key, and refuses a `..` path component. It does not refuse every key that names another object:

- A colon selects a backend: a server that runs with its default backend reads `default:report` as the key `report` on the backend `default`.
- On the `local` backend `a/./b` and `a/b/` are the same object as `a/b`.

When a key comes from user input or another system, check it before `put`, `get`, `delete` and every other call that takes an object key:

```ruby
# Refuses a key that the server could refuse or read as another key.
def check_key(key)
  unless key.match?(%r{\A[a-zA-Z0-9_./-]+\z})
    raise ArgumentError, "key #{key.inspect} is empty or has a character that is not allowed"
  end
  key.split("/", -1).each do |component|
    if ["", ".", ".."].include?(component)
      raise ArgumentError, "key #{key.inspect} has the path component #{component.inspect}"
    end
  end
  key
end

client.delete(check_key("documents/report.pdf"))
```

#### Put Object

```ruby
# Simple upload
client.put("documents/report.pdf", pdf_data)

# Upload with metadata
metadata = ObjectStore::Models::Metadata.new(
  content_type: "application/pdf",
  custom: {
    "author" => "John Doe",
    "department" => "Engineering",
    "version" => "1.0"
  }
)

response = client.put("documents/report.pdf", pdf_data, metadata)
```

#### Get Object

Over REST, an object with content type `application/json` is parsed: `response.data` is then a Hash or an Array, not the stored text.

```ruby
response = client.get("documents/report.pdf")
File.write("downloaded.pdf", response.data)

puts "Content-Type: #{response.metadata.content_type}"
puts "Size: #{response.metadata.size} bytes"
puts "ETag: #{response.metadata.etag}"
```

The metadata that `get` returns depends on the transport. REST fills every field, with one exception: an object stored with `content_encoding` `gzip` or `deflate` arrives decompressed, and `content_encoding` is nil. gRPC leaves out `last_modified`. The Unix socket returns only `content_type`, `content_encoding` and `custom`, and MCP returns no metadata. Use `get_metadata` for the other fields: over REST it leaves out `content_encoding`, over gRPC `last_modified`.

#### Delete Object

```ruby
response = client.delete("documents/report.pdf")
puts "Deleted: #{response.success?}"
```

#### List Objects

```ruby
# List all objects
list = client.list

# List with prefix
list = client.list(prefix: "documents/")

# List with delimiter (directory-like structure)
list = client.list(prefix: "documents/", delimiter: "/")

# Pagination
list = client.list(max_results: 100, continue_from: next_token)

# Process results
list.objects.each do |obj|
  puts obj.key
end

# Check for more results
if list.truncated
  next_page = client.list(continue_from: list.next_token)
end
```

`max_results` defaults to 100, and REST returns at most 1000 for each call. Pass the same `prefix` and `delimiter` with `continue_from`. With a delimiter, REST and gRPC return the directories in `list.common_prefixes`; MCP and the Unix socket return none. MCP ignores `delimiter`.

`obj.metadata` is empty over REST and MCP: call `get_metadata` for the size of an object. gRPC fills it except for `last_modified`, and the Unix socket returns the size, the ETag and the modification time.

This applies to a server with a `local`, `memory` or `s3` backend. The `gcs` and `azure` backends list keys without metadata: over REST, `list` then fails when the page has objects, and over gRPC and the Unix socket only the key is filled.

#### Check Existence

```ruby
if client.exists?("documents/report.pdf")
  puts "File exists"
else
  puts "File not found"
end
```

### Metadata Operations

#### Get Metadata

```ruby
response = client.get_metadata("documents/report.pdf")

if response.success?
  metadata = response.metadata
  puts "Content-Type: #{metadata.content_type}"
  puts "Size: #{metadata.size}"
  puts "Custom metadata:"
  metadata.custom.each do |key, value|
    puts "  #{key}: #{value}"
  end
end
```

#### Update Metadata

```ruby
metadata = ObjectStore::Models::Metadata.new(
  content_type: "application/pdf",
  custom: {
    "author" => "Jane Smith",
    "version" => "2.0"
  }
)

response = client.update_metadata("documents/report.pdf", metadata)
puts "Updated: #{response.success?}"
```

### Health Check

```ruby
response = client.health

if response.healthy?
  puts "Server is healthy"
  puts "Status: #{response.status}"
else
  puts "Server is not healthy"
end
```

`healthy?` is true for `SERVING` (gRPC) and `healthy` (REST, MCP). Over the Unix socket the server answers `ok`, for which `healthy?` is false: compare `status` instead.

### Archive Operations

The server must be built with the `glacier` or `azurearchive` build tag to use that type. It refuses a `local` destination unless `archive.allow_client_local_destinations` is true.

```ruby
response = client.archive(
  "old-documents/archive.zip",
  destination_type: "glacier",
  destination_settings: {
    "region" => "us-east-1",
    "vaultName" => "my-vault"
  }
)

puts "Archived: #{response.success?}"
```

### Lifecycle Policies

#### Add Lifecycle Policy

```ruby
policy = ObjectStore::Models::LifecyclePolicy.new(
  id: "delete-old-logs",
  prefix: "logs/",
  retention_seconds: 30 * 24 * 60 * 60, # 30 days
  action: "delete"
)

response = client.add_policy(policy)
puts "Policy added: #{response[:success]}"
```

#### Archive Policy

```ruby
policy = ObjectStore::Models::LifecyclePolicy.new(
  id: "archive-old-data",
  prefix: "data/",
  retention_seconds: 90 * 24 * 60 * 60, # 90 days
  action: "archive",
  destination_type: "glacier",
  destination_settings: {
    "region" => "us-west-2",
    "vaultName" => "my-vault"
  }
)

client.add_policy(policy)
```

#### Get Policies

```ruby
response = client.get_policies

response[:policies].each do |policy|
  puts "Policy: #{policy.id}"
  puts "  Prefix: #{policy.prefix}"
  puts "  Retention: #{policy.retention_seconds} seconds"
  puts "  Action: #{policy.action}"
end

# Get the policies whose prefix is exactly "logs/"
response = client.get_policies(prefix: "logs/")
```

The Unix socket client ignores `prefix` and returns every policy. Over MCP, `retention_seconds` comes back in nanoseconds.

No transport returns `destination_type` or `destination_settings`. Over the Unix socket, the server also drops both when it adds a policy: add an `archive` policy over another transport.

#### Remove Policy

```ruby
response = client.remove_policy("delete-old-logs")
puts "Removed: #{response[:success]}"
```

#### Apply Policies

```ruby
response = client.apply_policies

puts "Applied #{response[:policies_count]} policies"
puts "Processed #{response[:objects_processed]} objects"
```

One call examines only the first 1000 objects that the backend lists. An object that it cannot delete or archive is left out of `objects_processed` and raises no error.

### Replication Policies

The server refuses credentials in `source_settings` and `destination_settings`. It must be built with the build tag of each backend the policy names, and it refuses a `local` backend unless `replication.allow_client_local_backends` is true.

#### Add Replication Policy

```ruby
policy = ObjectStore::Models::ReplicationPolicy.new(
  id: "s3-to-gcs-replication",
  source_backend: "s3",
  source_settings: {
    "bucket" => "my-s3-bucket",
    "region" => "us-east-1"
  },
  source_prefix: "data/",
  destination_backend: "gcs",
  destination_settings: {
    "bucket" => "my-gcs-bucket",
    "project" => "my-project"
  },
  check_interval_seconds: 3600, # Check every hour
  enabled: true,
  replication_mode: "transparent"
)

response = client.add_replication_policy(policy)
puts "Replication policy added: #{response[:success]}"
```

`enabled` defaults to false, `check_interval_seconds` to 3600 and `replication_mode` to `"transparent"`.

Not every transport sends the whole policy:

- gRPC does not send `encryption`.
- MCP does not send `replication_mode` and `encryption`.
- The Unix socket client sends only the ID, `source_prefix`, the destination backend and its settings, and `enabled`.

#### Get Replication Policies

```ruby
response = client.get_replication_policies

response[:policies].each do |policy|
  puts "Policy: #{policy.id}"
  puts "  Source: #{policy.source_backend}"
  puts "  Destination: #{policy.destination_backend}"
  puts "  Enabled: #{policy.enabled}"
end
```

#### Get Specific Replication Policy

```ruby
response = client.get_replication_policy("s3-to-gcs-replication")
policy = response[:policy]

puts "Policy: #{policy.id}"
puts "Check interval: #{policy.check_interval_seconds}s"
```

Over the Unix socket, `check_interval_seconds` is always 3600. Over gRPC, `replication_mode` is a symbol such as `:TRANSPARENT`.

#### Trigger Replication

```ruby
# Trigger all policies
response = client.trigger_replication

# Trigger specific policy
response = client.trigger_replication(policy_id: "s3-to-gcs-replication")

# Parallel replication with custom workers
response = client.trigger_replication(
  policy_id: "s3-to-gcs-replication",
  parallel: true,
  worker_count: 8
)

# Check results
result = response[:result]
puts "Synced: #{result[:synced]}"
puts "Deleted: #{result[:deleted]}"
puts "Failed: #{result[:failed]}"
puts "Bytes: #{result[:bytes_total]}"
```

These keys apply to REST, gRPC and MCP. The elapsed time is `result[:duration_ms]`, an integer, over gRPC and `result[:duration]`, a string such as `"2.5s"`, over REST and MCP. `worker_count` defaults to 4. The Unix socket client returns `:objects_synced`, `:objects_failed`, `:bytes_transferred` and `:errors`. `parallel` and `worker_count` take effect only over REST: the MCP and Unix socket clients do not send them, and the gRPC server ignores them.

The server binaries run neither lifecycle policies nor replication on a schedule. A sync happens only when triggered.

#### Get Replication Status

```ruby
response = client.get_replication_status("s3-to-gcs-replication")
status = response[:status]

puts "Total objects synced: #{status.total_objects_synced}"
puts "Total objects deleted: #{status.total_objects_deleted}"
puts "Total bytes synced: #{status.total_bytes_synced}"
puts "Total errors: #{status.total_errors}"
puts "Last sync: #{status.last_sync_time}" # REST only; nil elsewhere
puts "Average duration: #{status.average_sync_duration_ms}ms" # gRPC only; 0 elsewhere
puts "Sync count: #{status.sync_count}"
```

The Unix socket client fills only `policy_id`, `total_objects_synced` and `total_errors`. The other counts are 0, and `enabled` is false.

#### Remove Replication Policy

```ruby
response = client.remove_replication_policy("s3-to-gcs-replication")
puts "Removed: #{response[:success]}"
```

## Error Handling

### Exception Types

Which exception a failure raises depends on the transport:

| Failure | REST | gRPC | MCP, Unix |
|---|---|---|---|
| No connection | `Faraday::ConnectionFailed` | `ObjectStore::Error` | `ObjectStore::ConnectionError` |
| Timeout | `Faraday::TimeoutError` | `ObjectStore::TimeoutError` | `ObjectStore::TimeoutError` |
| Internal server error | `ObjectStore::ServerError` | `ObjectStore::Error` | `ObjectStore::ServerError` |

The REST client does not translate Faraday errors, so `rescue ObjectStore::Error` does not catch them. Rescue `Faraday::Error` as well.

- `ObjectStore::Error` - Base exception class, also raised for any other status
- `ObjectStore::NotFoundError` - Resource not found (404)
- `ObjectStore::ValidationError` - Server-side validation error (400), or a request body that is too large (413, REST only)
- `ObjectStore::AuthenticationError` - Unauthenticated (401)
- `ObjectStore::AuthorizationError` - Forbidden (403)
- `ObjectStore::AlreadyExistsError` - Resource already exists (409)
- `ObjectStore::RateLimitError` - Rate limited (429)
- `ObjectStore::TimeoutError` - Request timeout (not REST)
- `ObjectStore::ServerError` - Server error (5xx)
- `ObjectStore::ConnectionError` - Network connection error (MCP and Unix only)
- `ObjectStore::ProtocolError` - Malformed or unexpected wire response (MCP and Unix only)
- `ArgumentError` - Client-side input validation error (Ruby standard)

### Basic Error Handling

```ruby
require 'objstore'

client = ObjectStore::Client.new

begin
  client.get("non-existent-file.txt")
rescue ObjectStore::NotFoundError => e
  puts "File not found: #{e.message}"
rescue ObjectStore::ValidationError => e
  puts "Validation error: #{e.message}"
rescue ObjectStore::AuthenticationError => e
  puts "Authentication failed: #{e.message}"
rescue ObjectStore::AuthorizationError => e
  puts "Access denied: #{e.message}"
rescue ObjectStore::AlreadyExistsError => e
  puts "Already exists: #{e.message}"
rescue ObjectStore::RateLimitError => e
  puts "Rate limited: #{e.message}"
rescue ObjectStore::TimeoutError => e
  puts "Request timed out: #{e.message}"
rescue ObjectStore::ServerError => e
  puts "Server error: #{e.message}"
rescue ObjectStore::ConnectionError => e
  puts "Connection error: #{e.message}"
rescue ObjectStore::Error => e
  puts "General error: #{e.message}"
rescue Faraday::Error => e
  puts "REST connection error or timeout: #{e.message}"
end
```

### Input Validation

Inputs are validated before the call is sent. A key or policy ID of only spaces counts as empty:

```ruby
# Invalid key - raises ArgumentError
begin
  client.get("")  # Empty key
rescue ArgumentError => e
  puts e.message  # "Key must be a non-empty string"
end

begin
  client.get(nil)  # Nil key
rescue ArgumentError => e
  puts e.message  # "Key must be a non-empty string"
end

# Invalid data - raises ArgumentError
begin
  client.put("file.txt", nil)
rescue ArgumentError => e
  puts e.message  # "Data cannot be nil"
end

# Invalid IO - raises ArgumentError
begin
  client.put_stream("file.txt", "not an IO")
rescue ArgumentError => e
  puts e.message  # "IO object must respond to :read"
end

# Missing block - raises ArgumentError
begin
  client.get_stream("file.txt")  # No block provided
rescue ArgumentError => e
  puts e.message  # "Block required for streaming"
end

# Invalid policy ID - raises ArgumentError
begin
  client.remove_policy("")
rescue ArgumentError => e
  puts e.message  # "Policy ID must be a non-empty string"
end
```

## Development

Run from `api/sdks/ruby`. `make test` and `make integration-test` need Docker.

| Target | Action |
|---|---|
| `make install` | Install the dependencies |
| `make test` | Unit tests |
| `make coverage` | Unit tests with a coverage report, without Docker |
| `make integration-test` | Tests against a server built from this repository; see [spec/integration](spec/integration/README.md) |
| `make lint`, `make format` | Check and correct the code style |
| `make build` | Build the gem |
| `make console` | Interactive console with the SDK loaded |
| `make docs` | Generate the YARD reference |

## License

AGPL-3.0. See [LICENSE](LICENSE).
