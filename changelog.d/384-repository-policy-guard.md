### Changed

- `objstore-backup prune`, `verify` and `service --check`, and the service's
  own prune and verify, list the server's lifecycle policies first and fail,
  naming the policy, if a `delete` or `archive` policy covers the repository.
  They also fail if the policies cannot be listed within `--timeout` (for
  prune, `--prune-timeout`; 30 seconds if it is not set); the server asks for
  the `admin` action to list them. `service --check` now connects to the
  server. Upgrade a server with a cloud backend before you rely on the check:
  an older one can answer with an empty or partial list. (#384)

### Fixed

- `objstore-backup` fails if the server says a listing has more names but gives
  an empty or a repeated continuation token. It took the partial list as
  complete, so a `verify` could finish without checking every object. (#384)
- `objstore-backup` applies `--timeout` (for prune, `--prune-timeout`) to every
  request on every protocol. Over gRPC it was ignored, so a read that never
  ended held the service's verify and every backup after it. (#384)
