# Public surfaces

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-28
> Conflicts with this document are defects. Fix them here first.

A public surface is anything a user of go-objstore builds on: Go symbols, wire protocols, the command, the C library, the client SDKs and the data the library stores. [`api/surface/surfaces.json`](../../api/surface/surfaces.json) lists every one of them for tools. This page explains the list.

## Surfaces

"Release version" is the content of [`VERSION`](../../VERSION).

| Surface | Entry | Version comes from |
|---|---|---|
| `Storage` interface | `go-storage-interface` | Release version |
| `objstore` facade | `go-facade` | Release version |
| Protobuf service (gRPC) | `grpc` | The package name in `api/proto/objstore.proto`: `objstore.v1` |
| REST | `rest` | The path prefix in `pkg/server/rest/middleware.go`: `/api/v1` |
| QUIC | `quic` | Release version; the paths carry none |
| Unix socket | `unix-socket` | Release version; the messages carry only the JSON-RPC version |
| MCP | `mcp` | Release version; `protocolVersion` is the version of MCP itself |
| OpenAPI document | `openapi` | `info.version` in `api/openapi/objstore.yaml`, equal to the release version |
| `objstore` command: verbs, flags, output | `objstore-command` | Release version |
| C library's header | `c-library` | Release version; `make lib` generates the header, which is not committed |
| Client SDKs | `sdk-go`, `sdk-python`, `sdk-ruby`, `sdk-rust`, `sdk-typescript`, `sdk-csharp` | Each SDK's own manifest, equal to the release version |
| Encrypted object | `encrypted-object` | Version 1, implicit: the metadata has no version field, see below |
| Replication changelog | `replication-changelog` | Version 1, implicit: the records have no version field |
| Backup-agent snapshots | `backup-repository`, `backup-snapshot`, `backup-index`, `backup-pack`, `backup-prune-mark`, `backup-seal`, `backup-passphrase-key` | One constant for each stored form, in `backup/pkg/repo`, `backup/pkg/seal` and `backup/pkg/keyseam` |

The library writes no ciphertext format of its own for an encrypted object: the injected `Encrypter` does. The library's part is the metadata fields `encryption_algorithm` and `encryption_key_id`, and the same two with the prefix `at_rest_`. They have no version field, so their present form is version 1 by definition. See [Encryption](encryption.md).

## Compatibility rule

**Before the freeze.** Any surface may change, with no compatibility or migration code.

**From the freeze.** Within a major version:

- Nothing is removed and nothing changes in an incompatible way. Additions are allowed.
- A method added to an exported Go interface counts as incompatible, because `Storage` is implemented outside this module.
- Data written by an earlier release of the same major version stays readable.
- A deprecated name stays until the next major version.
- The upgrade from the previous release is tested in CI.

The `VERSION` file marks the freeze. No other value is committed.

| Version | Incompatible change |
|---|---|
| With `-alpha`, before the first release of its major version: `0.9.1-alpha`, `1.0.0-alpha`, `2.0.0-alpha` | Allowed |
| Without `-alpha`: `1.0.0-beta`, `1.0.0-rc.1`, `1.0.0` | Refused |
| With `-alpha`, after a release of its major version: `1.0.1-alpha`, `1.1.0-alpha` | Refused, because nothing is removed inside a major version |
| Lower than a frozen version on the main branch, frozen itself or not: `1.0.0-alpha` after `1.0.0-rc.1`, `1.0.1-alpha` after `1.0.1`, `1.0.0` after `1.1.0` | The version itself is refused: every guard fails |
| Of an earlier major version than the main branch has, an alpha or not: `1.0.0` after `2.0.0-alpha` | The version itself is refused: every guard fails |
| Not a semantic version | Every guard fails |

## Entry fields

| Field | Meaning |
|---|---|
| `name`, `kind` | The surface and the type of surface it is |
| `spec` | The words that name it in the `public-surface-stability` row of [SPEC.md](../SPEC.md) |
| `version_source` | Where the version is recorded: a `file` alone (its whole content), a `file` and a `pattern` whose group is the version, or a `file` and a Go `constant` |
| `also_in` | Other places that repeat the version |
| `before_freeze`, `after_freeze` | The compatibility rule |
| `baseline` | The file or directory that a guard compares the surface with |
| `note` | What a reader must know about the version |

A form without a version field has a `pattern` that finds the code defining it, and `implicit`, the version it has by definition. Its `note` is then required.

## Checks

The tests in `internal/surface` run with the unit tests. They fail when:

- a version source does not exist or cannot be read;
- the SPEC row names a surface that has no entry, or an entry names a surface that the row does not;
- a directory in `api/sdks` has no `sdk-<directory>` entry, or an SDK entry reads its version from outside its directory;
- the OpenAPI document or an SDK has a version other than the release version.

A pull request that changes no code skips the unit tests. The `Lint` job then runs `TestSurfacesListed`, `TestSDKsListed`, `TestBaselineFiles` and `TestUpgradeData`, named in `RELEASABILITY_TEST` in `.github/workflows/ci.yml`, because a document such as the SPEC can still disagree with the list, and the recorded data of a release is no code either. Under the freeze `TestUpgradeData` needs the tags and `origin/main`, so that job checks out the whole history.

To change the release version, edit `VERSION` and run `make version-sync`. `make version-check` verifies the result.

## Baselines

A baseline is a committed record of a surface. A guard, which is a Go test that runs with the unit tests, compares the code with it and fails on any difference.

| Surface | Baseline in `api/surface` | Test |
|---|---|---|
| Exported Go API, with the generated code in `api/proto` and the Go version of the Go SDK | `go-api.txt` | `TestGoAPI` in `internal/surface` |
| gRPC contract | `objstore.protoset` | `TestProto` in `internal/surface` |
| Source of the gRPC contract, `api/proto/objstore.proto` | `objstore.proto.sha256` | `TestProto` in `internal/surface` |
| MCP tools: names, arguments, types, allowed values, and the fields of their results with their types | `mcp-tools.txt` | `TestMCPTools` in `internal/surface` |
| C header: functions and includes | `c-header.txt` | `TestCHeader` in `internal/surface` |
| Client SDKs for Python, Ruby, Rust, TypeScript and C#: public types, functions, methods, fields, parameters, supported runtime versions | `sdk-<name>.txt` | `TestSDKs` in `internal/surface` |
| `objstore` command: commands, arguments and how many each command accepts, flags, defaults, flag groups | `command.txt` | `TestCommandSurface` in `cmd/objstore` |
| REST: the method and path of every served operation, with the kind of each path parameter | `rest-routes.txt` | `TestRESTSurface` in `pkg/server/rest` |
| QUIC: fixed requests, what the server reads from them and its responses | `quic.txt` | `TestWireSurface` in `pkg/server/quic` |
| Unix socket: the same for its messages | `unix-socket.txt` | `TestWireSurface` in `pkg/server/unix` |

`TestMCPTools` takes the tools from the answer of the server to `tools/list`, which is what a client sees. A tool that can be called but is not in that list counts as removed.

After an intended change of the routes, run `make surface-update`. `TestOpenAPIMatchesRoutes` compares the served operations with the OpenAPI document, in both directions.

The two `TestWireSurface` tests send requests that are written out in `wire_test.go`, not built by an SDK, to a server on a recording storage. A name that changes in the server and in its clients at once therefore still changes the baseline. Each line starts with the name of the request and one of three parts:

- `request`: a field that is sent. The test sends the request again without each field; a kind that starts with `required-` marks a field the server refuses to miss.
- `response`: a field, header or status that comes back. `of any value` marks a value that is not part of the contract, such as the text of a message.
- `storage`: what the storage was asked to do, which shows that the server read the field.

`TestWireRequestsAreComplete` fails when a route or method has no request. For a new one, or a new field, extend `wire_test.go` and run `make surface-update`, which writes these two baselines too.

`TestOpenAPI` in `internal/surface` records what the document promises inside those operations in `openapi.txt`: every operation ID and the name of every component, because generated clients name their methods and types after them, and every parameter, request body, response, response header and schema property with its type, `enum` values, limits and default. The schema of a parameter or a response header is recorded as that of a body is: its `items`, `properties` and `additionalProperties` have lines of their own. A default has a line of its own. It says what the server does when a client leaves the value out, so a changed or removed default is incompatible; a default where there was none is an addition. Under the freeze the test refuses a removed or changed line, a new parameter, body or request property that is required, and a response property that is no longer always there. A request object whose `additionalProperties` is a schema says so in its own line, so a limit on names and values that were free before is an incompatible change; `additionalProperties: true` is the same as none. A name that a `required` list has and `properties` does not is recorded too, with the type that `additionalProperties` gives or `any`. An `enum` that only requests use has one record for each value: a further value is an addition, and a lost value is incompatible. Any change of an `enum` in a response is incompatible, and so is one of an `enum` that requests and responses share. An operation also has a line for each security requirement that is enough to call it, or `no-security` when it needs none, whether the document sets the requirement for one operation or for all; the schemes that the requirements name have a line each. A further requirement to choose from is an addition, and an operation that starts to need credentials is an incompatible change. An operation has a line for each server that a client can send it to, with its place in the list: the servers of the operation, else those of its path, else those of the document. A generated client takes the first one when it is told nothing else. A server at the end of the list is therefore an addition; a changed, removed or moved one is an incompatible change. An operation has a line for each of its tags too, or `no-tag` when it has none, because a client generator can put the methods of each tag in a class of their own. A further tag is an addition. An operation that leaves a tag, or gets its first one, is an incompatible change. The reader knows the scheme types `apiKey` and `http` and fails at any other. A schema keyword that the reader does not know fails the test. A name with a dot, a space or a percent sign in it is written as in a URL, such as `client%2Eversion`, because a dot separates the parts of a symbol.

`TestRESTParameters` compares the query and header parameters that the document gives each operation with those that the handler of its route reads, in both directions. A handler that serves several routes is compared with each of their operations.

The help flag has lines at every command like any other flag: its type, its shorthand and the value it takes when none is given. They describe the flag that `cobra` adds, or the one that the command defines itself.

A command that runs has an `accepts N arguments` line for each number of positional arguments from 0 to 8 that it accepts. After them it has a line for each further number up to its maximum, or `accepts more arguments` when it has no maximum. A maximum for a command that had none is therefore an incompatible change, whatever the maximum is, and so is a lower maximum. A higher maximum is an addition, and so is the end of a maximum.

A flag group is a rule about flags that a command takes together. `command.txt` has a line for each at every command that runs and has all the flags of the group:

- `required-exclusion`: a call cannot have both flags.
- `required-together`: a call that has one of the flags needs the other too.
- `required-one-of`: a call needs at least one of the flags.

The first two are pairs, so a larger group has a line for each of its pairs. A new group is incompatible when it refuses a call that ran before. A new flag can therefore exclude an existing one, and a group can be removed.

`TestCommandOutput` in `cmd/objstore` compares the output in the default format, as JSON and as a table of the commands `put`, `get` to a file, `get --metadata`, `delete`, `list`, `exists`, `archive`, `config`, `health`, `policy add`, `list`, `remove` and `apply`, and `replication add`, `list`, `get`, `remove`, `status` and `trigger` with the files in `cmd/objstore/testdata/output`. In JSON a new field is an addition, and a field that is gone or has another value is an incompatible change. In the default format and in a table a new line is an addition, and every other change is incompatible. After an intended change, write the files again with `go test -tags local -run TestCommandOutput ./cmd/objstore -update`. The freeze applies to them as to every baseline. `TestGetToStdout` downloads a binary object with `get KEY` and `get KEY -` and compares stdout byte for byte with the object: a status line there would damage the file that a pipe writes.

`baseline` in the list names the baseline of the other surfaces that have one.

Run `make surface-update` to record a change, and commit the baselines in the same pull request, so the change shows in review. Under the freeze the target records additions only. It refuses an incompatible change, and also a baseline that is damaged or was deleted, because it cannot compare it. A new surface gets its first baseline when the main branch has none either.

Under the freeze a guard also compares the code with the baseline at the merge base of the branch and `origin/main`. A pull request that changes the code and its baseline together is therefore refused too. A guard that cannot read that commit fails and says what to fetch; a workflow needs `fetch-depth: 0`.

Before and under the freeze a guard also reads `VERSION` at that merge base. It refuses any version lower than a frozen one there, in the order of Semantic Versioning, and any version of an earlier major version. Between two alphas of one major version before the freeze every step is allowed. Before the freeze a guard reads nothing else there. A tree that is not a git repository, such as a source archive, then skips this check, and so does a repository without `origin/main` outside CI. In CI (`CI` is set) a missing `origin/main` fails the guard, as does any other git error.

After a change of `api/proto/objstore.proto`, run `scripts/generate-proto.sh` and then `make surface-update`. The target uses `protoc` to check that the generated code has the contract of the source, and records the source's checksum. A source with another checksum fails the test. The test also reads the `.proto` file itself and compares it with the generated code, so stale generated code fails in every run, with or without `protoc` and whatever the checksum says. The reader (`internal/surface/proto_reader.go`) knows the forms the file uses and fails at any other. The path of a `.proto` file is part of the contract, because clients import it: a file that is removed or renamed is an incompatible change, also when its declarations are still in another file, and a new file is an addition. A message, enum or service that moves to another file is an incompatible change too, because a client that imports only the old file no longer gets it. It is none when the old file imports the new one with `import public`; to take that `public` away later is one. The test also fails when the generated server (`objstore_grpc.pb.go`) does not register exactly the RPCs, with their stream modes and their request and response types, that the generated contract (`objstore.pb.go`) has.

`go-api.txt` has a `package` line for each import path, because a new package name breaks the callers even when the path stays. The line of a field that comes from an embedded unexported struct starts its kind with `promoted-`, because another package can select such a field but cannot name it in a composite literal. An alias of a type from another module has the methods and the fields of that type under its own name, because a new version of the module can change them. A method added to such an interface is an incompatible change.

The guard loads the packages for every platform that `release.yml` builds (`releaseTargets` in `internal/surface/goapi_snapshot.go`), so it also sees a change in a file for Windows alone. On each platform it loads them without a build tag (`no-tags`), with the tag of each backend alone, and with all of them (`all-backends`), so it also sees an export that moves to a file with a build tag. A line that every platform has in every build is written once. Any other line ends with the platforms or the builds that have it, such as `// linux/amd64, linux/arm64`, `// with awss3, all-backends` or `// windows/amd64 with awss3`. The comparison runs for each build on each platform: a symbol that one of them loses is an incompatible change.

A struct that `==` accepts has a second line, `comparable`. An unexported field that ends this is an incompatible change. A struct whose fields are all exported has the line `field-order`, because another package can write it without field names. Under the freeze it keeps exactly those fields in that order: an added field, exported or not, stops such a literal from compiling, and two fields of one type that change places exchange their values with no error. A new method of an interface that a type of another module can implement is an incompatible change, because that type stops compiling. This holds for the generated `ObjectStoreClient` too, so a new RPC is an addition in the gRPC contract and an incompatible change in the Go API. A type that implements `ObjectStoreServer` has to embed a generated type and gets the method from `UnimplementedObjectStoreServer`, so there the new method is an addition.

Such an interface has the kind `sealed-interface`. An interface gets it only when it has an unexported method and its package has a type with its name after `Unimplemented` that has all its methods. Every other interface with an unexported method has the kind `interface`, and a new method is an incompatible change: a type of another module can embed a type of the package for the unexported method and write the exported methods itself. A new unexported method is an incompatible change for both kinds.

`TestSDKs` reads the source of the SDKs, so it needs no other language tool. To record a change of an SDK, run `make surface-update`.

| SDK | What is public |
|---|---|
| Python | The modules of `objstore` without a leading underscore, the names that the package itself exports, with the object each one stands for, and the names in its `__all__` |
| Ruby | The files that `lib/objstore.rb` loads, without the methods below `private` |
| Rust | The public modules of the crate, from `src/lib.rs` on |
| TypeScript | What `src/index.ts` exports |
| C# | The `public` and `protected` members of the public types, with each `get`, `set` and `init` accessor marked when it is `protected`, and an `overridable` line for each member that a derived class can override or implement |

- A parameter has its position and its name, so a new name or another order is an incompatible change. A new parameter is an addition only if a caller can leave it out. A C# overload has the types of its parameters in its name, so any new parameter there replaces the overload and is incompatible.
- Rust, TypeScript and C# lines also hold the types.
- In Python the type of each parameter and of each result has a line of its own, when the source names it. A changed or removed type is incompatible, and a type where there was none is an addition. A constructor and a setter have no line for the result. The line of a model field holds its type. The line of a Python RPC names the stub class and the method that call it.
- In Python an imported name in an annotation, a base class or a default value is written as what it stands for, such as `typing.Optional` or `objstore.models.Metadata`. The test follows an import through the modules of the package, so another object behind the same name is incompatible. It refuses an import inside a class.
- A public attribute that a Python constructor sets on `self` has a line. So has each conversion that `#[from]` generates in Rust, as `implements From<...>`.
- In C# each type is written with its namespace, such as `ObjStore.SDK.Models.ObjectMetadata`, and an alias as the type that it stands for. The test follows the `using` lines of the file, the `global using` lines of every file and the `ImplicitUsings` of the project, so another type behind the same short name is incompatible. In the parameter types of an overload the name has `:` for each `.`. The table `csharpKnown` in `internal/surface/sdk.go` holds the namespace of each type from .NET and from another library. The test refuses a type that it cannot find, a name that two imported namespaces have, and an alias for an attribute.
- A C# class that declares no instance constructor has a line for the one without parameters that the compiler supplies, and so has every public struct. A constructor with a parameter that replaces it is therefore incompatible.
- The Python and Ruby files also list the messages, enums and RPCs of the generated gRPC code that those SDKs ship. That code can lag behind `api/proto/objstore.proto`, so the lines say what a user of the SDK has. A map field has a `map-entry` line and one line each for its key and its value. Each message field has a `json-name` line with the name that it has in JSON. The descriptor in the SDK decides that name: the `json_name` in it, or without one the name of the field in camel case. Another name is incompatible, and one that is written out but is the same as the default is no change. The Python file also has the classes and functions of the generated gRPC module with their parameters: the client `ObjectStoreStub`, `ObjectStoreServicer`, `ObjectStore` and the function that registers a servicer. For `objstore_pb2.py` it has a `bound` line for each message, enum and enum value that the module gives a name when Python imports it. The descriptor alone does not make those names. It also has what the type stub `objstore_pb2.pyi` declares: the classes, their bases, their attributes and the keywords of their constructors, because a type checker reads the stub and not the code.
- The limits, the configuration and the validators of a Python model have lines of their own, and so has the default value of a Python parameter or model field.
- The default value of a Ruby, C# or TypeScript parameter has a line, and so have the value of a public C# constant and the first value of a public C# property or field. A changed or removed one is incompatible.
- A Ruby constant that holds a list has an `entry` line for each element. A removed element is incompatible, and a new one is an addition.
- A C# property or field that is `required` is marked, because a caller must set it. Each attribute that decides the JSON form of a C# type or member, such as `JsonPropertyName`, has a line, and so has each `#[serde]` argument of a public Rust type that changes what is written or read.
- The `assembly` lines of the C# file hold the name of the assembly, the name of the package and each target framework, as the project file sets them. The build also generates public types from the `.proto` file, so an `assembly protobuf` line says that its messages are public (`Access Public`), and one more each that the client and the server are generated (`GrpcServices Client`, `GrpcServices Server`). An item without `Access` is public, and one without `GrpcServices` generates both. An item with the access `Internal` has no line, so the change to it is incompatible. The names of the types come from the gRPC contract, which `TestProto` guards with its `csharp_namespace`. The test refuses any other setting of a `Protobuf` item, and a file outside `api/proto`.
- The `distribution` line of the Python file holds the name under which a caller installs the SDK. It comes from the table `project` or `tool.poetry` in `pyproject.toml`. The test refuses a file without the name, and a `setup.py` or a second table that gives another one. It also refuses a setting of the build that can leave a module out of the wheel, because the guard lists the modules from the source.
- The `gem` line of the Ruby file holds the name of the gem. The test refuses an `objstore.gemspec` that does not set `name` exactly once, as a string. It also refuses one whose `files` and `require_paths` leave out a file that `lib/objstore.rb` loads, or are written in a form that the test does not know.
- The `package` line of the TypeScript file holds the name of the package, which a caller installs and imports. The test refuses a `package.json` without a name, or with `private` set, because npm does not publish it. The line `package types-format` holds the module format of the published types.
- A `runtime` line holds the versions of the language or its runtime that an SDK supports, as its package files set them, for example `gem runtime ruby >=2.7`. The same versions written in another way give the same line. A range that leaves out a version of the old one is incompatible, because the SDK can no longer be installed or built there. A range that holds all of them and more is an addition. These settings decide the line:
  - Ruby: `required_ruby_version` in `objstore.gemspec`.
  - Python: `requires-python` or the `python` entry of Poetry in `pyproject.toml`, and `python_requires` in `setup.py`. The line has the versions that all of them allow.
  - TypeScript: `node` in the `engines` of `package.json`. The test refuses any other engine.
  - Rust: `rust-version` in `Cargo.toml`, which the crate must declare, and the first Rust version that knows the `edition`. `rust-version` is the lowest version that builds the library when Cargo chooses dependencies that fit it: `CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback cargo +1.85 build --lib` without a `Cargo.lock`.
  - Go: the `go` line in `api/sdks/go/go.mod`. The `runtime` line is in `go-api.txt`.
  - C#: the target frameworks have `assembly` lines, as above.

  The test refuses a range in a form that it does not know, such as `!=`, with the file and the line.
- The public methods and the traits that a private Rust module gives to a public type have lines like those in a public module, whether the module is a file or inline.
- The `crate` lines of the Rust file hold the name of the library, which a caller writes in each path, and the name of the package. Without a `name` in `[lib]` the library has the name of the package, with `_` for each `-`.
- The line of each variant of a Rust enum without fields holds its value, such as `= 1`, because a caller can cast the variant to an integer. Another order of the variants is therefore an incompatible change.
- The lines of `grpc_client.pb` in the Rust file are the messages, enums and client that the build of the crate generates. The test derives them from the gRPC contract. A new message or RPC is an addition there, as it is in the gRPC contract. A new field of an existing message is an addition in the gRPC contract and in the Go API, but incompatible here. The fields of the generated structs are public, so it stops a struct literal of the message from compiling, and one in a `oneof` an exhaustive `match`. Under the freeze such a field is therefore refused, and it needs a new message or the next major version. A removed or renamed message, field or RPC and a changed type are incompatible too.
- The build script of the crate chooses the gRPC contract and the options for these lines, so the test refuses a missing `build.rs` and one that differs from the script it knows in more than comments and white space. It also refuses a `Cargo.toml` whose `build` names another script. To change the script, change `rustBuild` in `internal/surface/sdk.go` with it, and check that the lines still say what the build generates.
- The lines of the generated Rust client also hold its constructors and its settings, such as `new`, `connect`, `with_interceptor` and `max_decoding_message_size`. The generator writes them for every service, so the gRPC contract does not show them and the test knows them for one version: tonic-build 0.11, with tonic 0.11, prost 0.12 and prost-types 0.12. The `generated-with` lines pin these versions, and the test refuses a `Cargo.toml` that asks for another one, sets features of `tonic-build` or has a `patch` table. To take another version, compare the client that it generates with `rustClient` in `internal/surface/sdk.go`, and change that and `rustGenerators` with it.
- A new method without a body in a Rust trait or in a TypeScript or C# interface is incompatible, because a caller can implement it.
- The line of each member of a TypeScript enum holds its value. A member without one in the source has the number of the member before it plus one, so a member put before it, or another order, is an incompatible change. The test refuses a value that is an expression.
- A public TypeScript constant, field, parameter and result needs its type in the source. The test refuses one without it, with the file and the line, because the compiler would infer the type and the guard would not see a change of it. A constructor and a setter have no result.
- A new field of a TypeScript interface is incompatible unless it is optional.
- The line of an optional TypeScript method has `optional` before its result. A method that becomes optional is incompatible, because a caller has to check for it from then on, and so is one that is no longer optional.
- A new variant of a Rust enum, or a new field of a Rust struct whose fields are all public, is incompatible, because it stops an exhaustive `match` or a struct literal from compiling. This does not apply to a `non_exhaustive` type.
- The test knows the forms that the SDKs use. It fails with the file and the line at any other form that can declare a public name, for example a new Python decorator or a Rust macro. Then add the form to `internal/surface/sdk.go`, or write the declaration in a known form.

The guards do not see:

- in the SDKs: types in Ruby, attributes that a Python method other than the constructor sets on `self`, and the JSON values that the C# `ReplicationModeConverter` writes in code;
- the output of the `objstore` commands that `TestCommandOutput` does not run, and values that a flag accepts;
- a baseline edited by hand before the freeze, and a checksum of the `.proto` file edited by hand: only review stops that.

## Upgrade from an earlier release

`api/surface/upgrade/<version>` holds the data directory that the server of that release wrote. `<version>` is the release tag without the leading `v`, not the content of the release's `VERSION` file, which can differ. The file `<version>.commit` beside it holds the tag and the commit that wrote the data; the test fails when it is missing or names another tag. `TestConformanceUpgrade`, part of `make conformance-test`, starts the current server on a copy of each one that has the current major version, or, for the first frozen version of a new major, on a copy of the latest one of an earlier major version. Every transport must read, list, replace and delete the objects in it and read the replication policy. The Unix client does not return the interval of the policy, so the test reads it from the `schedule` field of the response.

After a release, run `make upgrade-data FROM=<tag>`, add its entry to `releaseFiles` in `internal/surface/upgrade_test.go`, and commit the new directory and its `.commit` file with it. `FROM` can also be a commit that has exactly one release tag; any other revision is refused. The target builds the server from the release's own source and `go.sum`. It does not write over a directory that exists, so remove an incomplete one that is not on the main branch yet, then run it again. Never change a recorded directory to make the test pass.

Under the freeze, `TestUpgradeData` in `internal/surface` fails when the data of the latest release of the same major version is missing or not complete. The first frozen version of a new major version (`2.0.0`, or its first candidate `2.0.0-rc.1`) has no such release when no alpha of it was tagged. It needs the data of the latest release of an earlier major version instead: `2.0.0` after `1.4.0` needs `api/surface/upgrade/1.4.0` and `1.4.0.commit`. Record that data before `VERSION` names the new major version, or in the same pull request. Complete data is the `.commit` file and every file in `upgradeFiles` in `internal/surface/upgrade.go`: the objects that the upgrade test reads, their metadata and the replication policy. A release can write more files. `releaseFiles` in `internal/surface/upgrade_test.go` has an entry for each recorded release with the files that it wrote beside those, and `TestUpgradeFiles` compares every directory with its own entry. The guard finds that release from the release tags of the root module (`v<version>`) that `HEAD` contains, not from `CHANGELOG.md`. That release can be an alpha: `1.0.0-rc.1` after `1.0.0-alpha` needs the data of `1.0.0-alpha`. While `VERSION` names the latest release, the release commit itself needs the data of the release before it; a commit after its tag needs its own data. The commit with which the release procedure restores the `go.mod` files, directly after the tag, counts as part of the release if it changes nothing else. It is an error when `HEAD` contains no release tag, when the clone is shallow, and when a version such as `1.0.1` or `1.1.0` has no earlier release of its major version, because then tags are missing.

`TestUpgradeData` compares every `.commit` file with its release tag, before the freeze too: the id must be the commit that the tag names, not the id of an annotated tag. A `.commit` file without its data directory, or with an empty one, fails too. When the clone does not have the tag, the test fails in CI. A local run then checks only that the file holds the tag and a full commit id; `git fetch --tags` gets the tags.

`TestUpgradeData` also fails, under the freeze, when a recorded file of a release differs from the one at the merge base with `origin/main`, is gone or was added, and when a link stands in place of the file or of a directory on its path. The data of a new release can be added. The same holds for the stored forms that an earlier release wrote, in `pkg/common/testdata/golden`, `pkg/replication/testdata/golden` and `backup/pkg/repo/testdata/golden`.

`TestConformanceUpgrade` serves the releases that have the major version of the `VERSION` file. When there is no directory of that major version and `VERSION` is frozen, it serves the latest directory of an earlier major version, the one that `TestUpgradeData` requires. So a new major version must read the stored forms of the last release before it. As soon as there is a directory of the new major version, the test leaves out those of the earlier ones. An alpha of a new major version may still change the stored forms and does not read them. The test also serves a copy in which every file is damaged, and fails if it does not find the damage. A second copy, in which only the interval of the replication policy differs, must fail through every transport.

The first directory is `0.9.2-alpha`. It holds every form that the test writes. 0.9.0-alpha has none: its source needs `go-enclave` v0.10.0-alpha, and the copy that the module proxy serves does not match the checksum in the release's `go.sum`.
