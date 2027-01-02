import { execFileSync } from 'child_process';
import {
  cpSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
} from 'fs';
import { tmpdir } from 'os';
import { join } from 'path';
import * as source from '../../src';

const root = join(__dirname, '..', '..');

// The one source of the contract, which the build copies into the package.
const contract = join(root, '..', '..', 'proto', 'objstore.proto');

// Calls a server that implements one RPC of the contract in the repository. The
// client knows this RPC only from the contract that the package ships.
const callServer = `
  const call = async (sdk, grpc, loader) => {
    const loaded = grpc.loadPackageDefinition(loader.loadSync(${JSON.stringify(contract)}));
    const server = new grpc.Server();
    server.addService(loaded.objstore.v1.ObjectStore.service, {
      exists: ({ request }, reply) => reply(null, { exists: request.key === 'a/key' }),
    });
    const port = await new Promise((resolve, reject) =>
      server.bindAsync('127.0.0.1:0', grpc.ServerCredentials.createInsecure(), (error, bound) =>
        error ? reject(error) : resolve(bound)
      )
    );
    const client = new sdk.GrpcClient({ address: '127.0.0.1:' + port });
    try {
      return { proto: client.protoPath, exists: (await client.exists({ key: 'a/key' })).exists };
    } finally {
      client.close();
      server.forceShutdown();
    }
  };`;

// Error settings that nothing can change any more, as a hardened program has them.
const lockSettings = `
  Object.defineProperty(Error, 'stackTraceLimit', { value: 0, writable: false, configurable: false });
  Object.defineProperty(Error, 'prepareStackTrace', {
    value: () => 'own',
    writable: false,
    configurable: false,
  });`;

interface Loaded {
  file: string;
  names: string[];
  proto: string;
  exists: boolean;
  before?: unknown;
  after?: unknown;
}

// The build runs on a copy, so it leaves the dist of the checkout alone and
// never tests an old one. The tests use the archive that npm would publish, and
// put nothing beside it: Node.js loads the package by its name from a project
// that has it in node_modules, as it does for a user.
describe('Packed package', () => {
  let dir: string;
  let project: string;
  let installed: string;

  const node = (...args: string[]) => {
    const out = execFileSync(process.execPath, args, { cwd: project, encoding: 'utf8' });
    return JSON.parse(out) as Loaded;
  };

  // Node.js before 22.7 reads a file in the format that this says, and guesses none.
  const format = (output: string) => {
    const manifest = readFileSync(join(installed, 'dist', output, 'package.json'), 'utf8');
    return (JSON.parse(manifest) as { type: string }).type;
  };

  beforeAll(() => {
    dir = realpathSync(mkdtempSync(join(tmpdir(), 'objstore-package-')));
    const build = join(dir, 'sdks', 'typescript');
    for (const name of [
      'package.json',
      'tsconfig.json',
      'tsconfig.cjs.json',
      'tsconfig.esm.json',
      'scripts',
      'src',
    ]) {
      cpSync(join(root, name), join(build, name), { recursive: true });
    }
    cpSync(contract, join(dir, 'proto', 'objstore.proto'));
    // Node.js and npm also look in the directories above for the dependencies.
    symlinkSync(join(root, 'node_modules'), join(dir, 'node_modules'));
    execFileSync('npm', ['run', 'build'], { cwd: build, stdio: 'pipe' });

    const packed = execFileSync('npm', ['pack', '--json', '--pack-destination', dir], {
      cwd: build,
      encoding: 'utf8',
      stdio: 'pipe',
    });
    const [{ filename }] = JSON.parse(packed) as { filename: string }[];
    project = join(dir, 'project');
    installed = join(project, 'node_modules', '@go-objstore', 'client');
    mkdirSync(installed, { recursive: true });
    execFileSync('tar', ['-xzf', join(dir, filename), '-C', installed, '--strip-components=1']);
  }, 180000);

  afterAll(() => {
    if (dir) {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it('ships the contract of the repository', () => {
    const shipped = readFileSync(join(installed, 'dist', 'proto', 'objstore.proto'), 'utf8');

    expect(shipped).toBe(readFileSync(contract, 'utf8'));
  });

  it('calls a server when loaded with import', () => {
    const loaded = node(
      '--input-type=module',
      '--eval',
      `import * as sdk from '@go-objstore/client';
      import grpc from '@grpc/grpc-js';
      import loader from '@grpc/proto-loader';
      import { fileURLToPath } from 'url';
      const file = fileURLToPath(import.meta.resolve('@go-objstore/client'));${callServer}
      const called = await call(sdk, grpc, loader);
      console.log(JSON.stringify({ file, names: Object.keys(sdk).sort(), ...called }));`
    );

    expect(loaded.file).toBe(join(installed, 'dist', 'esm', 'index.js'));
    expect(format('esm')).toBe('module');
    expect(loaded.names).toEqual(Object.keys(source).sort());
    expect(loaded.proto).toBe(join(installed, 'dist', 'proto', 'objstore.proto'));
    expect(loaded.exists).toBe(true);
  });

  it.each([
    ['are off', 'Error.stackTraceLimit = 0;'],
    [
      'are off and locked',
      "Object.defineProperty(Error, 'stackTraceLimit', { value: 0, writable: false });",
    ],
    ['have a format of their own', "Error.prepareStackTrace = () => 'own';"],
    [
      'have a locked format',
      "Object.defineProperty(Error, 'prepareStackTrace', { value: () => 'own', writable: false, configurable: true });",
    ],
    ['are locked for good', lockSettings],
  ])('calls a server when loaded with import while stack traces %s', (_name, setting) => {
    const loaded = node(
      '--input-type=module',
      '--eval',
      `import * as sdk from '@go-objstore/client';
      import grpc from '@grpc/grpc-js';
      import loader from '@grpc/proto-loader';${callServer}
      const settings = () =>
        ['stackTraceLimit', 'prepareStackTrace'].map((name) => {
          const found = Object.getOwnPropertyDescriptor(Error, name);
          return found ? { ...found, value: String(found.value) } : null;
        });
      ${setting}
      const before = settings();
      const called = await call(sdk, grpc, loader);
      console.log(JSON.stringify({ before, after: settings(), ...called }));`
    );

    expect(loaded.proto).toBe(join(installed, 'dist', 'proto', 'objstore.proto'));
    expect(loaded.exists).toBe(true);
    expect(loaded.after).toEqual(loaded.before);
  });

  it('calls a server when loaded with require', () => {
    const loaded = node(
      '--input-type=commonjs',
      '--eval',
      `const sdk = require('@go-objstore/client');
      const file = require.resolve('@go-objstore/client');${callServer}
      call(sdk, require('@grpc/grpc-js'), require('@grpc/proto-loader')).then((called) =>
        console.log(JSON.stringify({ file, names: Object.keys(sdk).sort(), ...called }))
      );`
    );

    expect(loaded.file).toBe(join(installed, 'dist', 'cjs', 'index.js'));
    expect(format('cjs')).toBe('commonjs');
    expect(loaded.names).toEqual(Object.keys(source).sort());
    expect(loaded.proto).toBe(join(installed, 'dist', 'proto', 'objstore.proto'));
    expect(loaded.exists).toBe(true);
  });

  it('calls a server when loaded with require while stack traces are locked for good', () => {
    const loaded = node(
      '--input-type=commonjs',
      '--eval',
      `const sdk = require('@go-objstore/client');
      const grpc = require('@grpc/grpc-js');
      const loader = require('@grpc/proto-loader');${callServer}
      ${lockSettings}
      call(sdk, grpc, loader).then((called) => console.log(JSON.stringify(called)));`
    );

    expect(loaded.proto).toBe(join(installed, 'dist', 'proto', 'objstore.proto'));
    expect(loaded.exists).toBe(true);
  });

  it('ships the directory module of each format', () => {
    const shipped = (output: string) =>
      readFileSync(join(installed, 'dist', output, 'clients', 'directory.js'), 'utf8');

    expect(shipped('cjs')).toContain('__dirname;');
    expect(shipped('esm')).toBe(readFileSync(join(root, 'scripts', 'directory.mjs'), 'utf8'));
  });
});
