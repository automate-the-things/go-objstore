// The directory of this module in the ES module build, where __dirname does not
// exist. scripts/fix-esm.cjs puts this file in the place of the output of
// src/clients/directory.ts, because tsc also compiles src to CommonJS, where
// import.meta is a syntax error.
import { dirname } from 'path';
import { fileURLToPath } from 'url';

export const directory = dirname(fileURLToPath(import.meta.url));
