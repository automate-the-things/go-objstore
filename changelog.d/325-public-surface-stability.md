### Added

- surfaces: `api/surface/surfaces.json` lists every public surface with the source of its version. Tests compare the exported Go API, the gRPC contract, the OpenAPI document, the MCP tools, the C header and the `objstore` command tree with a committed baseline or with the code. `make surface-update` records an intended change. A version without `-alpha` is frozen: from then on it records additions only, and a deprecated name stays until the next major version. See `docs/architecture/surfaces.md` (#325)
- surfaces: the guard of the SDKs refuses a changed default in the Python SDK, a public member of the Rust SDK that moves behind `cfg(test)`, and an entry point or a class of the TypeScript SDK that no longer offers its value (#325)
- surfaces: the guard of the SDKs compares the classes of each entry point of the TypeScript SDK with the declared types, and records the modifiers of parameter properties. For the Python SDK it records the constraints, the configuration and the validators of each model. It refuses a Rust module file, or a rule for the compiled files of the C# project, that it cannot read (#325)
- surfaces: the baselines record a response header that is always there, a flag that hides the one of a parent command, and the methods and fields that a Go type gets from its embedded types (#325)
- surfaces: the baseline of the Go API records the struct tags of exported fields, because a tag decides the name of a field in the serialized form. The first frozen release of a major version is tested for the upgrade from the release before it (#325)
- surfaces: the baseline of the Go API marks a field that comes from an embedded unexported struct as promoted, because another package cannot name it in a composite literal (#325)
- surfaces: the baselines of the Python and Ruby SDKs record the map fields of the generated messages. The one of Python also records the generated client, servicer and registration function with their parameters (#325)
- surfaces: the baselines of the SDKs record the `required` members of the C# types, the JSON names of the C# and Rust types, and the assembly name, the package name and the target frameworks of the C# SDK (#325)

### Changed

- replication: `NewJSONLChangeLog` returns an error where the lock against other processes cannot be taken, because two processes could then lose each other's changes. The error is `errors.ErrUnsupported` when the platform or the file system has no file locks. `NewSingleProcessJSONLChangeLog` opens the log there, for a log that only one process uses (#325)
- replication: a change log that has reached its maximum size no longer moves to a backup while a policy still needs one of its changes. The new method `JSONLChangeLog.SetPolicies` names the policies, in the file `<log>.policy`. Then a full log moves to a backup when all of them have processed it, and it grows until then. Call it with the ids of all policies when the program starts, before the first sync, and again when a policy is added or retired. Without it, also after an upgrade, the active log stays bounded: a full log moves to a segment, `<log>.seg000001` and so on, where every sync still finds its pending changes. The segments stay on disk until `SetPolicies` names the policies that have processed them. `Rotate` still moves the whole log at once, with its segments. `docs/replication/README.md` gives the order of the steps for a rotation by hand and for a new policy (#325)
- replication: the path of a change log is resolved once, when the log is opened, also when it is absolute. The files beside the log are made in the directory where the system finds the log, also when `..` follows a symbolic link (#325)

### Fixed

- replication: a change that is recorded during a sync and takes the change log over its maximum size stays pending instead of moving to a backup (#325)
- replication: every change event that the log accepts can be acknowledged, and policies with ids too long for that are refused. The errors of the sync result name each change that was applied but not acknowledged (#325)
- replication: a delete that was applied but not marked as processed is settled by the next sync, also when the destination returns an error for the missing object (#325)
- replication: a sync reports an error when the change log was rotated before an applied change could be marked as processed (#325)
- replication: marking a change as processed no longer loads the whole change log into memory (#325)
- replication: the name of `<log>.partial` is on disk before the cut-off last line leaves the change log (#325)
- gcs: a lifecycle policy with a retention below one day replaces its rule when it is added again with another action. Before, the first rule stayed in the bucket beside the new one (#325)
- gcs: adding or removing a lifecycle policy keeps every other rule of the bucket that has further prefixes, further conditions or an action that no policy writes (#325)
- gcs, azure: a delete of a missing object returns an error that wraps `common.ErrKeyNotFound`, so a replication delete that is tried again settles. On Google Cloud Storage a delete in a missing bucket returns an error that wraps `common.ErrBucketNotFound` instead (#325)
- openapi: the document says that a policy with an existing ID replaces the stored one (201) or is refused (409), as the storage backend decides, for replication and for lifecycle policies. It also says that the interval of a replication policy is stored and returned but sets no schedule: all enabled policies run together, on the interval of the server (#325)
