### Added

- `common.ConditionalPutter`, an optional backend capability, and
  `objstore.PutIfAbsent`: store an object only when its key is free, decided in
  one step by the backend. The `local` backend has it, on a file system with
  hard links. Any other backend, and the encrypted wrapper, returns
  `ErrNotSupported` (#238).

### Changed

- A put by an identity with `write` and without `overwrite` is an atomic create
  on gRPC, REST, QUIC, MCP and the Unix socket. It cannot replace an object,
  also when several server processes or two backend names share one directory.
  A taken key is answered "already exists" (HTTP 409, gRPC `AlreadyExists`,
  JSON-RPC `-32005`), and a backend without an atomic create "not implemented"
  (HTTP 501, gRPC `Unimplemented`, JSON-RPC `-32006`), also for a new key. An
  identity that writes to such a backend needs `overwrite` (#238).
