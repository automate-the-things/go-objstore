### Added

- surfaces: `api/surface/surfaces.json` lists every public surface with the source of its version. Tests compare the exported Go API, the gRPC contract, the OpenAPI document, the MCP tools, the C header and the `objstore` command tree with a committed baseline or with the code. `make surface-update` records an intended change. A version without `-alpha` is frozen: from then on it records additions only, and a deprecated name stays until the next major version. See `docs/architecture/surfaces.md` (#325)
