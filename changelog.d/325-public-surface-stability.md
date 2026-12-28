### Added

- surfaces: `api/surface/surfaces.json` lists every public surface with the source of its version. Tests compare the exported Go API, the gRPC contract, the OpenAPI document, the MCP tools, the C header and the `objstore` command tree with a committed baseline or with the code. `make surface-update` records an intended change. A version without `-alpha` is frozen: from then on it records additions only, and a deprecated name stays until the next major version. See `docs/architecture/surfaces.md` (#325)

### Changed

- replication: `NewJSONLChangeLog` returns an error where the lock against other processes cannot be taken, because two processes could then lose each other's changes. The error is `errors.ErrUnsupported` when the platform or the file system has no file locks. `NewSingleProcessJSONLChangeLog` opens the log there, for a log that only one process uses (#325)
