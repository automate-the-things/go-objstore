### Fixed

- A replication policy added over the Unix socket now carries its source
  backend, source settings and replication mode, so it can sync.
  `add_replication_policy` on the Unix socket now needs `source_backend` and
  refuses a request without it; an empty `replication_mode` means
  `transparent`. The two get methods return the new fields.
- The Go, Python and TypeScript Unix socket clients send and read
  the source, the mode and the check interval of a replication policy.
- The Rust, Ruby and C# Unix socket clients send and read the source backend,
  source settings, replication mode and check interval of a replication policy
  (#398).
