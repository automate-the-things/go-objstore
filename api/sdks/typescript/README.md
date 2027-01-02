# go-objstore TypeScript SDK

> **Status: NORMATIVE** · Scope: go-objstore TypeScript SDK · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

TypeScript and JavaScript client for a [go-objstore](https://github.com/jeremyhahn/go-objstore) server over REST, gRPC, MCP and a Unix socket. It ships ESM, CommonJS and type declarations, and requires Node.js 18 or later.

## Installation

The npm package `@go-objstore/client` is published only for stable releases. For any other version, build it from a clone:

```bash
cd api/sdks/typescript
npm install
npm run build
```

Then, in your project:

```bash
npm install /path/to/clone/api/sdks/typescript
```

## Quick Start

### REST Client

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

```typescript
import { ObjectStoreClient } from '@go-objstore/client';

const client = new ObjectStoreClient({
  protocol: 'grpc',
  grpc: {
    address: 'localhost:50051',
    secure: false, // Use true for TLS
  },
});

// Same API as REST client
await client.put({
  key: 'data.json',
  data: Buffer.from(JSON.stringify({ hello: 'world' })),
});

const data = await client.get({ key: 'data.json' });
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

The Unix client speaks newline-delimited JSON-RPC 2.0 over a Unix domain socket
Authentication is handled server-side via peer credentials;
no credential is sent by the client. The client keeps one persistent connection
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
| Unix socket | `UnixClient` | `unix` | server-side peercred only |

`timeout` is in milliseconds and defaults to 30000 on REST, MCP and Unix. The gRPC config has no timeout.

## Streaming

`RestClient` and `GrpcClient` have `getStream(key)` and `putStream(key, stream)`.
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
fields. The server binaries do not read bearer tokens: they authenticate a
client certificate, or the peer credential on the Unix socket. A token is
useful behind a proxy, or with a server that embeds its own authenticator.
For gRPC with a client certificate, pass `credentials` (a grpc-js
`ChannelCredentials`).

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

#### Put

Store an object in the backend:

```typescript
const response = await client.put({
  key: 'path/to/file.txt',
  data: Buffer.from('content'),
  metadata: {
    contentType: 'text/plain',
    contentEncoding: 'gzip',
    custom: {
      key1: 'value1',
      key2: 'value2',
    },
  },
});

console.log('ETag:', response.etag);
```

#### Get

Retrieve an object:

```typescript
const response = await client.get({ key: 'path/to/file.txt' });
console.log('Data:', response.data);
console.log('Content Type:', response.metadata?.contentType);
console.log('Size:', response.metadata?.size);
```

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
  continueFrom: 'pagination-token',
});

for (const obj of response.objects) {
  console.log(`${obj.key}: ${obj.metadata?.size} bytes`);
}

// Pagination
if (response.truncated && response.nextToken) {
  const nextPage = await client.list({
    prefix: 'documents/',
    continueFrom: response.nextToken,
  });
}
```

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

`getPolicies` sets `providerOnly` on a policy that does not state its rule in
full, such as one with a tag or size filter. Only the storage provider can apply
it, and `addPolicy` refuses it with a `ValidationError`.

`keepNewest` is a number of backup sets, not of objects. A `delete` policy with it
keeps that many of the newest complete sets below its prefix at any age:

```typescript
await client.addPolicy({
  policy: {
    id: 'expire-backups',
    prefix: 'backups/db/', // empty or ending in '/'
    retentionSeconds: 86400 * 5,
    action: 'delete',
    keepNewest: 1,
  },
});
```

The code that uploads the backups writes each set and its `_COMPLETE` marker as [Keep the newest backup sets](../../../docs/lifecycle/README.md#keep-the-newest-backup-sets) says.
On a listed policy without the count `keepNewest` is 0 or absent. `addPolicy` refuses
a count that is not a whole number from 0 to 2147483647 with a `ValidationError`.

#### Apply Policies

```typescript
const response = await client.applyPolicies();
console.log(`Applied ${response.policiesCount} policies`);
console.log(`Processed ${response.objectsProcessed} objects`);
```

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

The server stores `checkIntervalSeconds` but its binaries do not run replication on that interval; call `triggerReplication`.

List, read and remove policies with `getReplicationPolicies({})`, `getReplicationPolicy({ id })` and `removeReplicationPolicy({ id })`.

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

Requires Node.js 18 or later, and Docker for the containerized targets.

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

Every client maps a server failure to a subclass of `ObjectStoreError`: `ObjectNotFoundError`, `ValidationError`, `AuthenticationError`, `AuthorizationError`, `AlreadyExistsError`, `RateLimitError`, `ServerError`, `ConnectionError` or `TimeoutError`.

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
