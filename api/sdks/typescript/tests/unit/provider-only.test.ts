import * as fs from 'fs';
import * as net from 'net';
import * as os from 'os';
import * as path from 'path';
import nock from 'nock';

// Mock the grpc-js module so no real proto loading or connections occur.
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
import { ServerError, ValidationError } from '../../src/errors';
import { IObjectStoreClient } from '../../src/types';

const listing = [
  { id: 'tagged', prefix: 'logs/', retention_seconds: 3600, action: 'delete', provider_only: true },
  { id: 'plain', prefix: 'tmp/', retention_seconds: 3600, action: 'delete' },
];

interface Harness {
  client: IObjectStoreClient;
  /** IDs of the policies the server was asked to add. */
  added: string[];
  close?: () => Promise<void>;
}

const baseUrl = 'http://localhost:8080';

function openRest(): Harness {
  const added: string[] = [];
  nock(baseUrl).get('/policies').reply(200, { policies: listing, success: true });
  nock(baseUrl)
    .persist()
    .post('/policies')
    .reply(201, (_uri: string, body: any) => {
      added.push(body.id);
      return { success: true };
    });
  return { client: new RestClient({ baseUrl }), added };
}

function openQuic(): Harness {
  const added: string[] = [];
  jest.spyOn(global, 'fetch').mockImplementation(async (_url: any, init?: any) => {
    if (init?.method === 'POST') {
      added.push(JSON.parse(init.body).id);
    }
    return new Response(JSON.stringify({ policies: listing, success: true }), {
      headers: { 'content-type': 'application/json' },
    });
  });
  return { client: new QuicClient({ address: 'localhost:8443', secure: false }), added };
}

function grpcClient(service: object): GrpcClient {
  (grpc.loadPackageDefinition as jest.Mock).mockReturnValue({
    objstore: { v1: { ObjectStore: jest.fn(() => ({ close: () => undefined, ...service })) } },
  });
  return new GrpcClient({ address: 'localhost:50051' });
}

function openGrpc(): Harness {
  const added: string[] = [];
  const client = grpcClient({
    getPolicies: (_req: any, _meta: any, callback: any) =>
      callback(null, {
        success: true,
        policies: listing.map((p) => ({
          id: p.id,
          prefix: p.prefix,
          // The proto loader decodes a 64-bit number as a string.
          retentionSeconds: String(p.retention_seconds),
          action: p.action,
          destinationType: '',
          destinationSettings: {},
          providerOnly: p.provider_only ?? false,
        })),
      }),
    addPolicy: (req: any, _meta: any, callback: any) => {
      added.push(req.policy.id);
      callback(null, { success: true });
    },
  });
  return { client, added };
}

function openMcp(): Harness {
  const added: string[] = [];
  nock(baseUrl)
    .persist()
    .post('/')
    .reply(200, (_uri: string, body: any) => {
      if (body.params.name === 'objstore_add_policy') {
        added.push(body.params.arguments.id);
      }
      const text = JSON.stringify({ success: true, policies: listing });
      return { jsonrpc: '2.0', id: body.id, result: { content: [{ type: 'text', text }] } };
    });
  return { client: new McpClient({ baseUrl }), added };
}

async function openUnix(): Promise<Harness> {
  const added: string[] = [];
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'provider-only-'));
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
          added.push(req.params.id);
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
    close: async () => {
      await new Promise((resolve) => server.close(resolve));
      fs.rmSync(dir, { recursive: true, force: true });
    },
  };
}

/**
 * A listed policy that only the provider can apply keeps its mark, and no client
 * sends it under another ID. A plain policy can be added again.
 */
describe('provider-only lifecycle policy', () => {
  afterEach(() => {
    nock.cleanAll();
    jest.restoreAllMocks();
  });

  it.each<[string, () => Harness | Promise<Harness>]>([
    ['rest', openRest],
    ['quic', openQuic],
    ['grpc', openGrpc],
    ['mcp', openMcp],
    ['unix', openUnix],
  ])('%s_provider_only_policy_round_trip', async (_name, open) => {
    const { client, added, close } = await open();
    try {
      const { policies } = await client.getPolicies();
      expect(policies.map((p) => [p.id, p.providerOnly])).toEqual([
        ['tagged', true],
        ['plain', false],
      ]);

      const [tagged, plain] = policies.map((p) => ({ ...p, id: `${p.id}-copy` }));
      await expect(client.addPolicy({ policy: tagged })).rejects.toThrow(ValidationError);
      await expect(client.addPolicy({ policy: tagged })).rejects.toThrow(
        'only the storage provider can apply this lifecycle policy'
      );
      await expect(client.addPolicy({ policy: plain })).resolves.toMatchObject({ success: true });
      expect(added).toEqual(['plain-copy']);
    } finally {
      await client.close();
      await close?.();
    }
  });
});

/** The proto loader decodes a 64-bit number as a string; the client returns a number. */
describe('64-bit fields of the gRPC policy calls', () => {
  const open = (value: string) => {
    const answer = (response: object) => (_req: any, _meta: any, callback: any) => callback(null, response);
    const replication = { id: 'r', checkIntervalSeconds: value };
    return grpcClient({
      getPolicies: answer({ success: true, policies: [{ id: 'p', retentionSeconds: value }] }),
      getReplicationPolicies: answer({ policies: [replication] }),
      getReplicationPolicy: answer({ policy: replication }),
    });
  };
  const calls: [string, (client: GrpcClient) => Promise<number>][] = [
    ['getPolicies', async (c) => (await c.getPolicies()).policies[0].retentionSeconds],
    ['getReplicationPolicies', async (c) => (await c.getReplicationPolicies()).policies[0].checkIntervalSeconds],
    ['getReplicationPolicy', async (c) => (await c.getReplicationPolicy({ id: 'r' })).policy!.checkIntervalSeconds],
  ];

  it.each(calls)('%s_returns_a_number', async (_name, read) => {
    await expect(read(open('9007199254740991'))).resolves.toBe(9007199254740991);
  });

  it.each(calls)('%s_refuses_a_number_out_of_the_safe_range', async (_name, read) => {
    await expect(read(open('9007199254740993'))).rejects.toThrow(ServerError);
  });
});
