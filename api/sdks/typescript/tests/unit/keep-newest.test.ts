import * as fs from 'fs';
import * as net from 'net';
import * as os from 'os';
import * as path from 'path';
import nock from 'nock';

// Mock the grpc-js module so no real proto loading or connections occur. The
// messages still go through the real definition, see throughProto.
jest.mock('@grpc/grpc-js', () => ({
  ...jest.requireActual('@grpc/grpc-js'),
  loadPackageDefinition: jest.fn(),
}));

jest.mock('@grpc/proto-loader', () => ({
  loadSync: jest.fn(() => ({})),
}));

import * as grpc from '@grpc/grpc-js';
import { GrpcClient } from '../../src/clients/grpc-client';
import { McpClient } from '../../src/clients/mcp-client';
import { QuicClient } from '../../src/clients/quic-client';
import { RestClient } from '../../src/clients/rest-client';
import { UnixClient } from '../../src/clients/unix-client';
import { ValidationError } from '../../src/errors';
import { IObjectStoreClient, LifecyclePolicy } from '../../src/types';

const listing = [
  { id: 'sets', prefix: 'backups/', retention_seconds: 86400, action: 'delete', keep_newest: 3 },
  { id: 'plain', prefix: 'tmp/', retention_seconds: 86400, action: 'delete' },
];

interface Harness {
  client: IObjectStoreClient;
  /** The policies the server was asked to add, as they arrive on the wire. */
  added: any[];
  /** The name of the count on this wire. */
  field: string;
  close?: () => Promise<void>;
}

const baseUrl = 'http://localhost:8080';

function openRest(): Harness {
  const added: any[] = [];
  nock(baseUrl).get('/policies').reply(200, { policies: listing, success: true });
  nock(baseUrl)
    .persist()
    .post('/policies')
    .reply(201, (_uri: string, body: any) => {
      added.push(body);
      return { success: true };
    });
  return { client: new RestClient({ baseUrl }), added, field: 'keep_newest' };
}

function openQuic(): Harness {
  const added: any[] = [];
  jest.spyOn(global, 'fetch').mockImplementation(async (_url: any, init?: any) => {
    if (init?.method === 'POST') {
      added.push(JSON.parse(init.body));
    }
    return new Response(JSON.stringify({ policies: listing, success: true }), {
      headers: { 'content-type': 'application/json' },
    });
  });
  const client = new QuicClient({ address: 'localhost:8443', secure: false });
  return { client, added, field: 'keep_newest' };
}

/**
 * Encodes and decodes a message with the definition of the servers, which is in
 * api/proto of the repository and in /app/proto of the test image.
 */
function throughProto(method: string, side: 'request' | 'response', message: object): any {
  const file = ['../../../../proto/objstore.proto', '../../proto/objstore.proto']
    .map((p) => path.join(__dirname, p))
    .find((p) => fs.existsSync(p));
  const definition = jest.requireActual('@grpc/proto-loader').loadSync(file, {
    keepCase: false,
    longs: String,
    enums: String,
    defaults: false,
    oneofs: true,
  });
  const call = definition['objstore.v1.ObjectStore'][method];
  return side === 'request'
    ? call.requestDeserialize(call.requestSerialize(message))
    : call.responseDeserialize(call.responseSerialize(message));
}

function openGrpc(): Harness {
  const added: any[] = [];
  const service = {
    close: () => undefined,
    getPolicies: (_req: any, _meta: any, callback: any) =>
      callback(
        null,
        throughProto('GetPolicies', 'response', {
          success: true,
          policies: listing.map((p) => ({
            id: p.id,
            prefix: p.prefix,
            retentionSeconds: p.retention_seconds,
            action: p.action,
            keepNewest: p.keep_newest,
          })),
        })
      ),
    addPolicy: (req: any, _meta: any, callback: any) => {
      added.push(throughProto('AddPolicy', 'request', req).policy);
      callback(null, { success: true });
    },
  };
  (grpc.loadPackageDefinition as jest.Mock).mockReturnValue({
    objstore: { v1: { ObjectStore: jest.fn(() => service) } },
  });
  return { client: new GrpcClient({ address: 'localhost:50051' }), added, field: 'keepNewest' };
}

function openMcp(): Harness {
  const added: any[] = [];
  nock(baseUrl)
    .persist()
    .post('/')
    .reply(200, (_uri: string, body: any) => {
      if (body.params.name === 'objstore_add_policy') {
        added.push(body.params.arguments);
      }
      const text = JSON.stringify({ success: true, policies: listing });
      return { jsonrpc: '2.0', id: body.id, result: { content: [{ type: 'text', text }] } };
    });
  return { client: new McpClient({ baseUrl }), added, field: 'keep_newest' };
}

async function openUnix(): Promise<Harness> {
  const added: any[] = [];
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'keep-newest-'));
  const socketPath = path.join(dir, 's.sock');
  const server = net.createServer((socket) => {
    let buf = '';
    socket.on('data', (chunk: Buffer) => {
      buf += chunk.toString('utf8');
      let idx: number;
      while ((idx = buf.indexOf('\n')) !== -1) {
        const req = JSON.parse(buf.substring(0, idx));
        buf = buf.substring(idx + 1);
        let result: unknown = listing;
        if (req.method === 'add_policy') {
          added.push(req.params);
          result = { status: 'ok' };
        }
        socket.write(JSON.stringify({ jsonrpc: '2.0', id: req.id, result }) + '\n');
      }
    });
    socket.on('error', () => undefined);
  });
  await new Promise<void>((resolve) => server.listen(socketPath, resolve));
  return {
    client: new UnixClient({ socketPath }),
    added,
    field: 'keep_newest',
    close: async () => {
      await new Promise((resolve) => server.close(resolve));
      fs.rmSync(dir, { recursive: true, force: true });
    },
  };
}

/**
 * Every client lists and sends the number of backup sets a policy keeps, and
 * refuses a count no server accepts before it sends anything.
 */
describe('keepNewest of a lifecycle policy', () => {
  afterEach(() => {
    nock.cleanAll();
    jest.restoreAllMocks();
  });

  const transports: [string, () => Harness | Promise<Harness>][] = [
    ['rest', openRest],
    ['quic', openQuic],
    ['grpc', openGrpc],
    ['mcp', openMcp],
    ['unix', openUnix],
  ];

  it.each(transports)('%s_keep_newest_round_trip', async (_name, open) => {
    const { client, added, field, close } = await open();
    try {
      const { policies } = await client.getPolicies();
      expect(policies.map((p) => [p.id, p.keepNewest])).toEqual([
        ['sets', 3],
        ['plain', 0],
      ]);

      for (const policy of policies) {
        await expect(client.addPolicy({ policy })).resolves.toMatchObject({ success: true });
      }
      expect(added.map((p) => p.id)).toEqual(['sets', 'plain']);
      expect(added[0][field]).toBe(3);
      // JSON leaves the field out for a policy without the setting. In a
      // protobuf message a zero is the same as an absent field.
      expect(added[1][field]).toBe(field === 'keep_newest' ? undefined : 0);
    } finally {
      await client.close();
      await close?.();
    }
  });

  it.each(transports)('%s_refuses_a_bad_keep_newest', async (_name, open) => {
    const { client, added, close } = await open();
    const policy: LifecyclePolicy = {
      id: 'sets',
      prefix: 'backups/',
      retentionSeconds: 86400,
      action: 'delete',
    };
    try {
      for (const count of [-1, 1.5, 2147483648, NaN, '3' as any]) {
        await expect(
          client.addPolicy({ policy: { ...policy, keepNewest: count } })
        ).rejects.toThrow(ValidationError);
      }
      expect(added).toEqual([]);

      await client.addPolicy({ policy: { ...policy, keepNewest: 2147483647 } });
      expect(added).toHaveLength(1);
    } finally {
      await client.close();
      await close?.();
    }
  });
});
