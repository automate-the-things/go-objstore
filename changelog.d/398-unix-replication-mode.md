### Fixed

- A replication policy added over the Unix socket now carries its source
  backend, source settings and replication mode, so it can sync.
  `add_replication_policy` on the Unix socket now needs `source_backend` and
  refuses a request without it; an empty `replication_mode` means
  `transparent`. The two get methods return the new fields.
