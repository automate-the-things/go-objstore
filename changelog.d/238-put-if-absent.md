### Added

- `common.ConditionalPutter`, an optional backend capability, and
  `objstore.PutIfAbsent`: store an object only when its key is free, decided in
  one step by the backend. The `local` backend has it, on a file system with
  hard links, and so has `memory`. The encrypted wrapper passes the call to the
  storage it wraps. Any other backend, also below the wrapper, returns
  `ErrNotSupported` (#238).

### Changed

- A put by an identity with `write` and without `overwrite` is an atomic create
  on gRPC, REST, QUIC, MCP and the Unix socket. It cannot replace an object,
  also when several server processes or two backend names share one directory.
  A taken key is answered "already exists" (HTTP 409, gRPC `AlreadyExists`,
  JSON-RPC `-32005`), and a backend without an atomic create "not implemented"
  (HTTP 501, gRPC `Unimplemented`, JSON-RPC `-32006`), also for a new key. An
  identity that writes to such a backend needs `overwrite` (#238).
- The handler of `mcp.NewHTTPHandler` authenticates and authorizes each request
  itself, also when an application mounts it without `Server.Start`. An
  application that wrapped it in its own authentication must now also set the
  server's `Authenticator` and `Authorizer` (#238).
- A put by a direct call of the MCP `Server.CallTool` needs `write` from the
  server's `Authorizer` for the anonymous principal, and `overwrite` to replace
  an object. The default one grants both (#238).
- On gRPC, an authorizer installed with `AuthorizationUnaryInterceptor` or
  `AuthorizationStreamInterceptor` also decides about `overwrite`. Next to the
  server's own authorizer, both must allow it (#238).
- On REST, a router with more than one `AuthorizationMiddleware` replaces an
  object only when every authorizer allows `overwrite` (#238).

### Fixed

- `local`: a put or a delete of a key below a symlink to a directory of the
  store no longer removes the symlink (#238).
- `local`: a create on a dangling symlink, or one whose lookup of the taken name
  fails, returns an error of its own and not "already exists" (#238).
- QUIC: an upload without a `Content-Length` that is larger than the limit is
  refused with 413. Before, the server stored the part up to the limit and
  answered 201 (#238).
- MCP over HTTP: a request whose body cannot be read to its end is refused before
  authorization, with 413 past the size limit and 400 otherwise. Before, the part
  that was read ran if it was a complete call (#238).
