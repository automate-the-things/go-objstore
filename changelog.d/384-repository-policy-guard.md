### Changed

- `objstore-backup prune`, `verify` and `service --check`, and the service's
  own prune, list the server's lifecycle policies first and fail, naming the
  policy, if a `delete` or `archive` policy covers the repository. They also
  fail if the policies cannot be listed; the server asks for the `admin` action
  to list them. `service --check` now connects to the server. (#384)
