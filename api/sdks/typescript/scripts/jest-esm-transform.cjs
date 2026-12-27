// Jest transform for ESM-only packages (nock and its dependencies): the test
// runtime is CommonJS, so transpile them and give import.meta.url its
// CommonJS equivalent, which TypeScript does not rewrite.
const { default: tsJest } = require('ts-jest');

const transformer = tsJest.createTransformer({
  diagnostics: false,
  tsconfig: {
    allowJs: true,
    esModuleInterop: true,
    isolatedModules: true,
    module: 'commonjs',
    target: 'ES2022',
  },
});

module.exports = {
  getCacheKey: (source, path, options) => transformer.getCacheKey(source, path, options),
  process: (source, path, options) =>
    transformer.process(
      source.replaceAll('import.meta.url', "require('node:url').pathToFileURL(__filename).href"),
      path,
      options
    ),
};
