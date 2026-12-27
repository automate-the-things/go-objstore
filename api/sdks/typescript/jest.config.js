module.exports = {
  preset: 'ts-jest',
  testEnvironment: 'node',
  roots: ['<rootDir>/tests'],
  testMatch: ['**/__tests__/**/*.ts', '**/?(*.)+(spec|test).ts'],
  transform: {
    '^.+\\.ts$': 'ts-jest',
    // nock and its dependencies ship ES modules only; transpile them to CommonJS.
    '^.+\\.m?js$': '<rootDir>/scripts/jest-esm-transform.cjs',
  },
  transformIgnorePatterns: [
    '/node_modules/(?!(nock|@mswjs/interceptors|@open-draft/until|rettime)/)',
  ],
  collectCoverageFrom: [
    'src/**/*.ts',
    '!src/**/*.d.ts',
    '!src/generated/**',
    '!src/index.ts',
  ],
  coverageDirectory: 'coverage',
  coverageReporters: ['text', 'lcov', 'html'],
  coverageThreshold: {
    global: {
      branches: 70,
      functions: 95,
      lines: 93,
      statements: 93,
    },
  },
  moduleFileExtensions: ['ts', 'tsx', 'js', 'mjs', 'jsx', 'json', 'node'],
  testTimeout: 30000,
};
