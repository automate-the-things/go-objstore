import { execFileSync } from 'child_process';
import {
  cpSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from 'fs';
import { tmpdir } from 'os';
import { join } from 'path';
import * as source from '../../src';

const root = join(__dirname, '..', '..');

// The image of the unit tests has no objstore.proto, and the client needs only
// the name of the service from it.
const contract = 'syntax = "proto3"; package objstore.v1; service ObjectStore {}';

// Creates the client without a server: gRPC connects with the first call.
const createClient = `
  const client = new sdk.GrpcClient({ address: 'localhost:1' });
  const proto = client.protoPath;
  client.close();`;

// The build runs on a copy, so it leaves the dist of the checkout alone and
// never tests an old one. Node.js loads the package by its name, through the
// "exports" of package.json, as it does for a user.
describe('Built package', () => {
  let dir: string;

  const node = (...args: string[]) => {
    const out = execFileSync(process.execPath, args, { cwd: dir, encoding: 'utf8' });
    return JSON.parse(out) as { file: string; names: string[]; proto: string };
  };

  // Node.js before 22.7 reads a file in the format that this says, and guesses none.
  const format = (output: string) => {
    const manifest = readFileSync(join(dir, 'dist', output, 'package.json'), 'utf8');
    return (JSON.parse(manifest) as { type: string }).type;
  };

  beforeAll(() => {
    dir = realpathSync(mkdtempSync(join(tmpdir(), 'objstore-package-')));
    for (const name of [
      'package.json',
      'tsconfig.json',
      'tsconfig.cjs.json',
      'tsconfig.esm.json',
      'scripts',
      'src',
    ]) {
      cpSync(join(root, name), join(dir, name), { recursive: true });
    }
    mkdirSync(join(dir, 'proto'));
    writeFileSync(join(dir, 'proto', 'objstore.proto'), contract);
    symlinkSync(join(root, 'node_modules'), join(dir, 'node_modules'));
    execFileSync('npm', ['run', 'build'], { cwd: dir, stdio: 'pipe' });
  }, 180000);

  afterAll(() => {
    if (dir) {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it('loads with import', () => {
    const loaded = node(
      '--input-type=module',
      '--eval',
      `import * as sdk from '@go-objstore/client';
      import { fileURLToPath } from 'url';
      const file = fileURLToPath(import.meta.resolve('@go-objstore/client'));${createClient}
      console.log(JSON.stringify({ file, proto, names: Object.keys(sdk).sort() }));`
    );

    expect(loaded.file).toBe(join(dir, 'dist', 'esm', 'index.js'));
    expect(format('esm')).toBe('module');
    expect(loaded.proto).toBe(join(dir, 'proto', 'objstore.proto'));
    expect(loaded.names).toEqual(Object.keys(source).sort());
  });

  it('loads with require', () => {
    const loaded = node(
      '--input-type=commonjs',
      '--eval',
      `const sdk = require('@go-objstore/client');
      const file = require.resolve('@go-objstore/client');${createClient}
      console.log(JSON.stringify({ file, proto, names: Object.keys(sdk).sort() }));`
    );

    expect(loaded.file).toBe(join(dir, 'dist', 'cjs', 'index.js'));
    expect(format('cjs')).toBe('commonjs');
    expect(loaded.proto).toBe(join(dir, 'proto', 'objstore.proto'));
    expect(loaded.names).toEqual(Object.keys(source).sort());
  });
});
