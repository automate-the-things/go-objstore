# ObjectStore Ruby SDK

> **Status: NORMATIVE** · Scope: go-objstore Ruby SDK · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Ruby client for a [go-objstore](https://github.com/jeremyhahn/go-objstore) server over REST, gRPC, MCP and a Unix socket. Requires Ruby 2.7 or later.

## Installation

Add the gem to your Gemfile from the repository:

```ruby
gem 'objstore', git: 'https://github.com/jeremyhahn/go-objstore.git', glob: 'api/sdks/ruby/*.gemspec'
```

```bash
bundle install
```

## Quick Start

### Basic Usage

```ruby
require 'objstore'

# Create a client (defaults to REST protocol)
client = ObjectStore::Client.new

# Upload an object
response = client.put("my-file.txt", "Hello, World!")
puts "Upload successful: #{response.success?}"
puts "ETag: #{response.etag}"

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
  puts "  #{obj.key} - #{obj.metadata.size} bytes"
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

The constructor is `ObjectStore::Client.new(protocol: :rest, host: "localhost", port: nil, use_ssl: false, timeout: 30, token: nil, headers: {}, tenant_id: nil, socket_path: "/tmp/objstore.sock")`. `timeout` is in seconds. Certificates are verified against the system trust store; no transport takes a client certificate. Failed calls are not retried; the MCP and Unix socket clients reconnect once when the server has closed an idle connection.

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
  client.put_stream("huge_file.bin", file, chunk_size: 65536)  # 64 KB chunks
end
```

#### Streaming Download

```ruby
# Download to file
File.open("output.mp4", "wb") do |file|
  metadata = client.get_stream("videos/large_video.mp4") do |chunk|
    file.write(chunk)
  end
  puts "Downloaded #{metadata.size} bytes"
end

# Process chunks without saving to disk
total_size = 0
client.get_stream("videos/large_video.mp4") do |chunk|
  total_size += chunk.bytesize
  # Process chunk (e.g., compute hash, analyze content, etc.)
end
puts "Total size: #{total_size} bytes"

# Progress tracking
downloaded = 0
expected_size = client.get_metadata("videos/large_video.mp4").metadata.size

client.get_stream("videos/large_video.mp4") do |chunk|
  downloaded += chunk.bytesize
  progress = (downloaded.to_f / expected_size * 100).to_i
  puts "Progress: #{progress}%"
end
```

### Object Operations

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

```ruby
response = client.get("documents/report.pdf")
File.write("downloaded.pdf", response.data)

puts "Content-Type: #{response.metadata.content_type}"
puts "Size: #{response.metadata.size} bytes"
puts "ETag: #{response.metadata.etag}"
```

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
  puts "#{obj.key}: #{obj.metadata.size} bytes"
end

# Check for more results
if list.truncated
  next_page = client.list(continue_from: list.next_token)
end
```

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

# Get policies for specific prefix
response = client.get_policies(prefix: "logs/")
```

`policy.provider_only` is true on a policy that does not state its rule in full, for example one that also filters by tag or size. Only the storage provider can apply it. `add_policy` refuses such a policy with `ObjectStore::ProviderOnlyPolicyError`, a `ValidationError`, because the new rule would match more objects.

`keep_newest` is a number of backup sets, not of objects. A `delete` policy with it keeps that many of the newest complete sets below its prefix at any age:

```ruby
client.add_policy(ObjectStore::Models::LifecyclePolicy.new(
  id: "expire-backups",
  prefix: "backups/db/", # empty or ending in "/"
  retention_seconds: 86400 * 5,
  action: "delete",
  keep_newest: 1
))
```

The code that uploads the backups writes each set and its `_COMPLETE` marker as [Keep the newest backup sets](../../../docs/lifecycle/README.md#keep-the-newest-backup-sets) says. A listed policy without the count has `keep_newest` 0. `add_policy` refuses a count that is not a whole number from 0 to 2147483647 with `ObjectStore::InvalidKeepNewestError`, before it sends a request.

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

### Replication Policies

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

These keys apply to REST and gRPC. The elapsed time is `result[:duration_ms]`, an integer, over gRPC and `result[:duration]`, a string such as `"2.5s"`, over REST. The Unix socket client returns `:objects_synced`, `:objects_failed`, `:bytes_transferred` and `:errors`. The MCP and Unix socket clients do not send `parallel` or `worker_count`.

The server binaries run neither lifecycle policies nor replication on a schedule. A sync happens only when triggered.

#### Get Replication Status

```ruby
response = client.get_replication_status("s3-to-gcs-replication")
status = response[:status]

puts "Total objects synced: #{status.total_objects_synced}"
puts "Total objects deleted: #{status.total_objects_deleted}"
puts "Total bytes synced: #{status.total_bytes_synced}"
puts "Total errors: #{status.total_errors}"
puts "Last sync: #{status.last_sync_time}"
puts "Average duration: #{status.average_sync_duration_ms}ms" # gRPC only; 0 elsewhere
puts "Sync count: #{status.sync_count}"
```

#### Remove Replication Policy

```ruby
response = client.remove_replication_policy("s3-to-gcs-replication")
puts "Removed: #{response[:success]}"
```

## Error Handling

### Exception Types

- `ObjectStore::Error` - Base exception class
- `ObjectStore::NotFoundError` - Resource not found (404)
- `ObjectStore::ValidationError` - Server-side validation error (400)
- `ObjectStore::AuthenticationError` - Unauthenticated (401)
- `ObjectStore::AuthorizationError` - Forbidden (403)
- `ObjectStore::AlreadyExistsError` - Resource already exists (409)
- `ObjectStore::RateLimitError` - Rate limited (429)
- `ObjectStore::TimeoutError` - Request timeout
- `ObjectStore::ServerError` - Server error (5xx)
- `ObjectStore::ConnectionError` - Network connection error
- `ObjectStore::ProviderOnlyPolicyError` - Only the storage provider can apply the lifecycle policy; a `ValidationError`
- `ObjectStore::InvalidKeepNewestError` - The `keep_newest` of a lifecycle policy is not a whole number from 0 to 2147483647; a `ValidationError`
- `ObjectStore::ProtocolError` - Malformed or unexpected wire response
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
end
```

### Input Validation

Inputs are validated before the call is sent:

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

Run from `api/sdks/ruby`. The test targets need Docker.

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
