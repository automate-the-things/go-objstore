# go-objstore TypeScript SDK

> **Status: NORMATIVE** · Scope: go-objstore TypeScript SDK · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

TypeScript and JavaScript client for a [go-objstore](https://github.com/jeremyhahn/go-objstore) server over REST, gRPC, MCP and a Unix socket. It ships ESM, CommonJS and type declarations, and requires Node.js 18 or later.

## Installation

The npm package `@go-objstore/client` is published only for stable releases. For any other version, build it from a clone:

```bash
git clone https://github.com/jeremyhahn/go-objstore.git
cd go-objstore/api/sdks/typescript
npm install
npm run build
```

Then, in your project:

```bash
npm install /path/to/go-objstore/api/sdks/typescript
```

## Quick Start

### Start a server

From a clone of this repository:

```bash
make build-server
./bin/objstore-server -path ./data
```

REST listens on port 8080 and gRPC on port 50051, both on loopback. Add `-mcp` for MCP on port 8081, `-unix -unix-socket /tmp/objstore.sock` for the Unix socket, or `-quic -quic-self-signed` for QUIC on UDP port 4433 with a self-signed certificate.

### REST Client

The examples use `import` and top-level `await`, so run them as an ES module: a `.mjs` file, or `"type": "module"` in `package.json`.

```typescript
import { ObjectStoreClient } from '@go-objstore/client';

const client = new ObjectStoreClient({
  protocol: 'rest',
  rest: {
    baseUrl: 'http://localhost:8080',
    timeout: 30000,
  },
});

// Upload an object
await client.put({
  key: 'documents/file.pdf',
  data: Buffer.from('file contents'),
  metadata: {
    contentType: 'application/pdf',
    custom: {
      author: 'example',
    },
  },
});

// Download an object
const response = await client.get({ key: 'documents/file.pdf' });
console.log('Data:', response.data.toString());
console.log('Metadata:', response.metadata);

// List objects
const list = await client.list({ prefix: 'documents/' });
console.log('Objects:', list.objects);

// Check if object exists
const exists = await client.exists({ key: 'documents/file.pdf' });
console.log('Exists:', exists.exists);

// Delete an object
await client.delete({ key: 'documents/file.pdf' });
```

### gRPC Client

The gRPC client has two limits:

- It reads `objstore.proto` when it is constructed, and the package does not contain that file. Copy it into the clone first.
- It works only from CommonJS. The ES module build throws a `ReferenceError` on `__dirname`.

```bash
cd go-objstore/api/sdks/typescript
mkdir -p proto && cp ../../proto/objstore.proto proto/
```

```typescript
const { ObjectStoreClient } = require('@go-objstore/client');

const client = new ObjectStoreClient({
  protocol: 'grpc',
  grpc: {
    address: 'localhost:50051',
    secure: false, // Use true for TLS
  },
});

// Same API as REST client
async function main() {
  await client.put({
    key: 'data.json',
    data: Buffer.from(JSON.stringify({ hello: 'world' })),
  });

  const response = await client.get({ key: 'data.json' });
  console.log(response.data.toString());
}

main();
```

### QUIC/HTTP3 Client

`MISSING`: `QuicClient` sends HTTP/1.1 over TCP (`fetch`), and the server's QUIC listener accepts HTTP/3 over UDP only, so the client cannot reach it. It works only through a gateway that serves the same routes over HTTPS.

### MCP (Model Context Protocol) Client

The MCP transport uses HTTP POST JSON-RPC 2.0 to the server base URL (path `/`):

```typescript
import { ObjectStoreClient, McpClient } from '@go-objstore/client';

// Via the unified factory:
const client = new ObjectStoreClient({
  protocol: 'mcp',
  mcp: {
    baseUrl: 'http://localhost:8081',
    token: process.env.OBJSTORE_TOKEN,   // adds Authorization: Bearer <token>
    tenantId: process.env.TENANT_ID,     // adds X-Tenant-ID header
    timeout: 15000,
  },
});

// Or directly:
const mcp = new McpClient({ baseUrl: 'http://localhost:8081' });
await mcp.put({ key: 'hello.txt', data: Buffer.from('Hello MCP!') });
```

### Unix Domain Socket Client

The Unix client speaks newline-delimited JSON-RPC 2.0 over a Unix domain socket.
The client sends no credential. When the `auth` section of the server
configuration is set, the server authenticates the peer credential of the
socket; without it, the server does not authenticate. The client keeps one persistent connection
open, serializes requests over it, and reconnects after the server closes an
idle connection. `socketPath` is required.

```typescript
import { ObjectStoreClient, UnixClient } from '@go-objstore/client';

// Via the unified factory:
const client = new ObjectStoreClient({
  protocol: 'unix',
  unix: { socketPath: '/var/run/objstore.sock', timeout: 10000 },
});

// Or directly:
const unix = new UnixClient({ socketPath: '/var/run/objstore.sock' });
await unix.put({ key: 'hello.txt', data: Buffer.from('Hello Unix!') });
```

## Transport Summary

| Protocol | Class | Config key | Auth |
|---|---|---|---|
| REST/HTTP | `RestClient` | `rest` | `token`, `tenantId`, `headers` |
| gRPC | `GrpcClient` | `grpc` | `token`, `tenantId`, `headers` (gRPC metadata) |
| QUIC/HTTP3 | `QuicClient` | `quic` | `MISSING` (see above) |
| MCP HTTP | `McpClient` | `mcp` | `token`, `tenantId`, `headers` |
| Unix socket | `UnixClient` | `unix` | none; the server reads the peer credential |

`timeout` is in milliseconds and defaults to 30000 on REST, MCP and Unix. The gRPC config has no timeout.

The MCP and Unix clients drop some request fields without an error:

| Method | MCP | Unix socket |
|---|---|---|
| `list` | Drops `delimiter` | Sends every field |
| `addPolicy` | Sends every field | Drops `destinationType` and `destinationSettings`, so an archive policy has no destination |
| `getPolicies` | Sends every field | Drops `prefix`, so it returns every policy |
| `addReplicationPolicy` | Sends every field | Sends only part of the policy. Use the gRPC client |
| `triggerReplication` | Drops `parallel` and `workerCount` | Drops `parallel` and `workerCount` |

Neither client returns common prefixes from `list` or an `etag` from `put`.

The gRPC client sends `parallel` and `workerCount`, but the server ignores them: they take effect only over REST.

## Size limits

The server limits the size of one request:

| Transport | Limit | Largest object |
|---|---|---|
| REST | 100 MiB body | 100 MiB |
| gRPC | 32 MiB message by default; the server setting `grpc.max_recv_msg_size` changes it | just under the limit |
| MCP | 100 MiB body, base64 data | about 75 MiB |
| Unix socket | 10 MiB line, base64 data | about 7.5 MiB |

The Unix server closes the connection when a line is too long, and the client throws `ConnectionError`.

## Streaming

`RestClient`, `GrpcClient` and `QuicClient` have `getStream(key)` and `putStream(key, stream)`.
`ObjectStoreClient`, `McpClient` and `UnixClient` do not. REST streams both
ways. gRPC streams downloads, and buffers an upload in memory before it sends it.

```typescript
import { RestClient } from '@go-objstore/client';
import { Readable } from 'stream';

const client = new RestClient({ baseUrl: 'http://localhost:8080' });

// Download without buffering the whole response:
const readable = await client.getStream('large-file.bin');
readable.pipe(process.stdout);

// Upload from a Node.js Readable or AsyncIterable:
async function* chunks(): AsyncIterable<Buffer> {
  yield Buffer.from('part1');
  yield Buffer.from('part2');
}
await client.putStream('large-file.bin', Readable.from(chunks()));
```

## App-layer Auth

The REST, MCP and gRPC clients accept optional `token`, `tenantId` and `headers`
fields. The server binaries do not read bearer tokens. When the `auth` section of
the server configuration is set, they authenticate a client certificate, or the
peer credential on the Unix socket; without it, they serve every client without
authentication. A token is useful behind a proxy, or with a server that embeds
its own authenticator. The REST and MCP clients have no option for a client
certificate, so they reach a server with `auth` only through a proxy that
presents one.
For gRPC with a client certificate, pass `credentials` (a grpc-js
`ChannelCredentials`) together with `secure: true`.

```typescript
// REST
const client = new RestClient({
  baseUrl: 'http://localhost:8080',
  token: 'my-bearer-token',       // Authorization: Bearer my-bearer-token
  tenantId: 'tenant-123',         // X-Tenant-ID: tenant-123
  headers: { 'X-Trace-ID': 'r1' }, // arbitrary extra headers
});

// gRPC (forwarded as gRPC metadata on every call)
const grpc = new GrpcClient({
  address: 'localhost:50051',
  token: 'my-bearer-token',
  tenantId: 'tenant-123',
});
```

## API Documentation

### Object Operations

**Check every key before you pass it to an object call.** The rules are in [Check keys](../README.md#check-keys).

#### Put

Store an object in the backend:

```typescript
const response = await client.put({
  key: 'path/to/file.txt',
  data: Buffer.from('content'),
  metadata: {
    contentType: 'text/plain',
    custom: {
      key1: 'value1',
      key2: 'value2',
    },
  },
});

console.log('ETag:', response.etag);
```

- `data` is a `Buffer`. Only `contentType`, `contentEncoding` and `custom` are written; the server sets the size, time and ETag.
- Over gRPC, `response.etag` is empty when the request has no `metadata`.
- Over REST, an object without `contentType` is stored as `application/json`. `putStream` takes no metadata: over REST the object is stored as `application/octet-stream`, and over gRPC the client sends no content type.
- Set `contentEncoding: 'gzip'` only when `data` is compressed. The REST client decompresses such an object on `get`, and fails when the data is not gzip.

#### Get

Retrieve an object:

```typescript
const response = await client.get({ key: 'path/to/file.txt' });
console.log('Data:', response.data);
console.log('Content Type:', response.metadata?.contentType);
console.log('Size:', response.metadata?.size);
```

The metadata depends on the transport. MCP returns only `size`; call `getMetadata` for the other fields. The Unix socket returns no `etag` and no `lastModified`; `list` has them.

#### Delete

Remove an object:

```typescript
await client.delete({ key: 'path/to/file.txt' });
```

#### List

List objects with optional filtering:

```typescript
const response = await client.list({
  prefix: 'documents/',
  delimiter: '/',
  maxResults: 100,
  continueFrom: 'pagination-token', // nextToken of the previous page; leave out for the first page
});

for (const obj of response.objects) {
  console.log(`${obj.key}: ${obj.metadata?.size} bytes`);
}

// Pagination
if (response.truncated && response.nextToken) {
  const nextPage = await client.list({
    prefix: 'documents/',
    delimiter: '/',
    maxResults: 100,
    continueFrom: response.nextToken,
  });
}
```

Over MCP, `list` returns keys only, so `obj.metadata` is `undefined`. Over REST, `list` returns no content type and no content encoding, and `size` is `undefined` for an empty object.

The `gcs` and `azure` backends list keys without metadata: over REST, `list` then fails when the page has objects, and over gRPC and the Unix socket only the key is filled.

#### Exists

Check if an object exists:

```typescript
const response = await client.exists({ key: 'path/to/file.txt' });
if (response.exists) {
  console.log('Object exists');
}
```

### Metadata Operations

#### Get Metadata

Retrieve metadata without downloading the object:

```typescript
const response = await client.getMetadata({ key: 'path/to/file.txt' });
console.log('Content Type:', response.metadata?.contentType);
console.log('Size:', response.metadata?.size);
console.log('Custom Metadata:', response.metadata?.custom);
```

REST returns no `contentEncoding`, and `size` is `undefined` for an empty object. The Unix socket returns only `contentType`, `contentEncoding` and `custom`.

#### Update Metadata

Update object metadata:

```typescript
await client.updateMetadata({
  key: 'path/to/file.txt',
  metadata: {
    contentType: 'application/json',
    custom: {
      version: '2.0',
      updated: new Date().toISOString(),
    },
  },
});
```

### Lifecycle Policies

#### Add Policy

```typescript
await client.addPolicy({
  policy: {
    id: 'delete-old-logs',
    prefix: 'logs/',
    retentionSeconds: 86400 * 30, // 30 days
    action: 'delete',
  },
});
```

#### Archive Policy

```typescript
await client.addPolicy({
  policy: {
    id: 'archive-old-data',
    prefix: 'archive/',
    retentionSeconds: 86400 * 90, // 90 days
    action: 'archive',
    destinationType: 'glacier',
    destinationSettings: {
      region: 'us-east-1',
      vaultName: 'my-vault',
    },
  },
});
```

Remove a policy with `removePolicy({ id })`.

#### Get Policies

```typescript
const response = await client.getPolicies({ prefix: 'logs/' });
for (const policy of response.policies) {
  console.log(`Policy ${policy.id}: ${policy.action} after ${policy.retentionSeconds}s`);
}
```

Over gRPC, `retentionSeconds` is a string at run time, although its type is `number`. Convert it with `Number()` before you calculate with it. Over MCP, it is in nanoseconds; divide it by 1e9. No transport returns the destination of an archive policy.

#### Apply Policies

```typescript
const response = await client.applyPolicies();
console.log(`Applied ${response.policiesCount} policies`);
console.log(`Processed ${response.objectsProcessed} objects`);
```

The server binaries do not apply policies on a schedule. Call `applyPolicies`. One call checks only the first list page of the storage, up to 1000 objects.

On `s3`, `gcs` and `azure` storage, `addPolicy` writes a lifecycle rule to the provider, which applies it without that call. The rule counts in days, one at least, and an archive rule moves the object to the archive class of the provider, not to `destinationType`.

### Replication Policies

#### Add Replication Policy

```typescript
import { ReplicationMode } from '@go-objstore/client';

await client.addReplicationPolicy({
  policy: {
    id: 's3-to-gcs',
    sourceBackend: 's3',
    sourceSettings: {
      bucket: 'source-bucket',
      region: 'us-east-1',
    },
    sourcePrefix: 'data/',
    destinationBackend: 'gcs',
    destinationSettings: {
      bucket: 'destination-bucket',
      project: 'my-project',
    },
    checkIntervalSeconds: 3600, // Check every hour
    enabled: true,
    replicationMode: ReplicationMode.TRANSPARENT,
    encryption: {
      source: {
        enabled: true,
        provider: 'custom',
        defaultKey: 'source-key-id',
      },
      destination: {
        enabled: true,
        provider: 'custom',
        defaultKey: 'dest-key-id',
      },
    },
  },
});
```

The server refuses credentials in `sourceSettings` and `destinationSettings`. It must be built with the build tag of each backend the policy names, and it refuses a `local` backend unless `replication.allow_client_local_backends` is true.

The server binaries do not set encrypter factories: they store `encryption`, but `triggerReplication` copies the objects without encrypting them. An enabled layer without a factory leaves the bytes of the objects unchanged, but it can still change the metadata of the copy. On a `local` or `s3` destination, the destination layer, in `transparent` mode, replaces the copied `encryption_algorithm` with `none` and the copied `encryption_key_id` with an empty value. A `gcs` or `azure` destination stores no custom metadata with a copy, with or without a layer. In both cases the replica of an encrypted object no longer names its algorithm and key. Leave the layers disabled when a server runs the policy. Over REST and MCP, the server also drops `defaultKey`.

The server stores `checkIntervalSeconds` but its binaries do not run replication on that interval; call `triggerReplication`.

List, read and remove policies with `getReplicationPolicies({})`, `getReplicationPolicy({ id })` and `removeReplicationPolicy({ id })`. Over gRPC, `replicationMode` in the answer is the string `TRANSPARENT` or `OPAQUE`, not a `ReplicationMode` value. The Unix socket returns only `id`, `sourcePrefix`, `destinationBackend`, `destinationSettings` and `enabled`; the other fields are empty, except `replicationMode`, which is always `TRANSPARENT`. MCP does not return `encryption`.

#### Trigger Replication

```typescript
const response = await client.triggerReplication({
  policyId: 's3-to-gcs',
  parallel: true,
  workerCount: 4,
});

console.log(`Synced: ${response.result?.synced}`);
console.log(`Deleted: ${response.result?.deleted}`);
console.log(`Failed: ${response.result?.failed}`);
console.log(`Duration: ${response.result?.durationMs}ms`);
```

`parallel` and `workerCount` take effect only over REST.

`durationMs` is set over gRPC only. It is `undefined` over REST and `0` over MCP and the Unix socket.

#### Get Replication Status

```typescript
const response = await client.getReplicationStatus({ id: 's3-to-gcs' });
const status = response.status!;

console.log(`Total synced: ${status.totalObjectsSynced}`);
console.log(`Total deleted: ${status.totalObjectsDeleted}`);
console.log(`Total bytes: ${status.totalBytesSynced}`);
console.log(`Errors: ${status.totalErrors}`);
console.log(`Last sync: ${status.lastSyncTime}`);
```

`averageSyncDurationMs` is `0` over MCP and the Unix socket, and over REST when the average is one minute or more. The Unix socket fills only `policyId`, `totalObjectsSynced`, `totalErrors` and `lastSyncTime`.

### Archive Operations

```typescript
await client.archive({
  key: 'old-data/file.tar.gz',
  destinationType: 'glacier',
  destinationSettings: {
    region: 'us-east-1',
    vaultName: 'my-vault',
  },
});
```

The server must be built with the `glacier` or `azurearchive` build tag to use that type. It refuses a `local` destination unless `archive.allow_client_local_destinations` is true.

### Health Check

```typescript
import { HealthStatus } from '@go-objstore/client';

const response = await client.health();
if (response.status === HealthStatus.SERVING) {
  console.log('Service is healthy');
} else {
  console.log('Service is not healthy:', response.message);
}
```

Over the Unix socket the server answers `ok`, which the client reports as `UNKNOWN`.

## Development

Run the targets from `api/sdks/typescript`. They need Node.js 18 or later, and Docker for the containerized targets.

| Target | Runs |
|--------|------|
| `make install` | `npm install` |
| `make build` | The build |
| `make test-unit` | Unit tests on the host |
| `make test` | Unit tests in Docker |
| `make integration-test` | Integration tests in Docker against a server container |
| `make coverage` | Coverage report |
| `make lint`, `make format` | Lint and format |

## Type Definitions

Request, response and model types are exported from the package root:

```typescript
import type {
  ObjectStoreClient,
  PutRequest,
  PutResponse,
  GetRequest,
  GetResponse,
  Metadata,
  LifecyclePolicy,
  ReplicationPolicy,
} from '@go-objstore/client';
```

## Error Handling

The error class depends on the transport:

| Transport | Error |
|---|---|
| REST | `ObjectNotFoundError`, `ValidationError`, `AuthenticationError`, `AuthorizationError`, `AlreadyExistsError`, `RateLimitError` or `ServerError`; `ConnectionError` when there is no response, also after a timeout |
| MCP | The same classes for a JSON-RPC error; a plain `Error` for an HTTP or network failure |
| Unix socket | The same classes for a JSON-RPC error; `ConnectionError` for a socket failure or a timeout |
| gRPC | `ConnectionError` for every failed call; read `statusCode`: 404 not found, 401 not authenticated, 403 not permitted, 503 server not available, 408 deadline exceeded, 500 for every other status |
| QUIC | A plain `Error` |

The gRPC, MCP and Unix clients also check a request before they send it, and throw `ValidationError` for one that is not valid, such as an empty key. They do not check `getPolicies`, `triggerReplication` or the gRPC `getStream`.

Over REST, `get` throws `ObjectNotFoundError` for every failure to read the object, also when the storage is not available.

The `ObjectStoreClient` constructor throws a plain `Error` when the section for the selected `protocol` is missing.

All of these classes extend `ObjectStoreError`, which has `code` and `statusCode`. A failed call always throws; `success` in a REST, MCP or Unix answer is always `true`. `TimeoutError` and `PolicyNotFoundError` are exported but never thrown.

Over REST, MCP and the Unix socket:

```typescript
import { ObjectNotFoundError } from '@go-objstore/client';

try {
  await client.get({ key: 'non-existent' });
} catch (error) {
  if (error instanceof ObjectNotFoundError) {
    console.error('not found');
  } else {
    throw error;
  }
}
```

## Resource Cleanup

Always close the client when done:

```typescript
await client.close();
```

## License

AGPL-3.0 or commercial. See [LICENSE](../../../LICENSE) and [LICENSE-COMMERCIAL.md](../../../LICENSE-COMMERCIAL.md).
