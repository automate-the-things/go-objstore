### Added

- `common.ConditionalPutter`, an optional backend capability, and
  `objstore.PutIfAbsent`: store an object only when its key is free, decided in
  one step by the backend. The `local` backend has it on Linux, on a file system
  with hard links, and so have `memory` and `s3`. The encrypted wrapper passes the
  call to the storage it wraps. Any other backend, also below the wrapper,
  returns `ErrNotSupported` (#238).
- `s3`: the setting `endpointConditionalPut`. With a custom `endpoint` an atomic
  create is refused with `ErrNotSupported` unless the setting is `"true"`, which
  states that the endpoint honors `If-None-Match: *` on `PutObject`. A value
  other than `"true"` and `"false"` is a configuration error (#238).

### Changed

- **BREAKING:** a metadata update needs `overwrite` beside `write` on gRPC, REST,
  QUIC, MCP and the Unix socket, also by a direct call of the MCP
  `Server.CallTool`. A caller without `overwrite` is refused, whether the key has
  an object or not (#238).
- `local`: `PutIfAbsent` is served on Linux only. On any other system it returns
  `ErrNotSupported`, so a caller without `overwrite` cannot put there (#238).
- **BREAKING:** a server without a backend name refuses a key or a list prefix
  with a colon, with `common.ErrInvalidArgument`. The text before the colon
  would be read as a backend name (#238).
- **BREAKING:** the `local` backend refuses with `common.ErrInvalidArgument`
  (#238):
  - a key that is not in its cleaned form, such as `a/./b` or `a/`, for reads,
    writes, deletes, and the parts and the completion of a multipart upload. A
    list prefix may still end with a slash.
  - a write to a key whose directory path passes a symlink to a directory. Write
    to the key of the target. Reads still follow the symlink.
  - a write to a key that differs from a stored one only in letter case, on a
    file system that ignores letter case.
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

- `s3`: a configuration that fails leaves the earlier client, bucket and
  settings of the store in place (#238).
- `s3`: a create-only put returns an error when its body cannot go back to its
  start, and refuses a body larger than 5 GiB, the largest single put (#238).
- REST: a middleware that runs after the authorization can no longer remove the
  overwrite check of a request (#238).
- `local`: a create-only put publishes nothing when its context ends during the
  last name lookup, and is refused on Android like on every system other than
  Linux (#238).

- `gcs`: a failed put no longer replaces the stored object with the part that was
  uploaded. The upload is cancelled (#238).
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
