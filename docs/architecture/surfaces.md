# Public surfaces

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-26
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
| Encrypted object | `encrypted-object` | None: see below |
| Replication changelog | `replication-changelog` | Version 1, implicit: the records have no version field |
| Backup-agent snapshots | `backup-repository`, `backup-snapshot`, `backup-index`, `backup-pack`, `backup-prune-mark`, `backup-seal`, `backup-passphrase-key` | One constant for each stored form, in `backup/pkg/repo`, `backup/pkg/seal` and `backup/pkg/keyseam` |

The library writes no ciphertext format of its own for an encrypted object: the injected `Encrypter` does. The library's part is the metadata fields `encryption_algorithm` and `encryption_key_id`, and the same two with the prefix `at_rest_`. They have no version. See [Encryption](encryption.md).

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

A form without a version field has a `pattern` that finds the code defining it, and either `implicit` (the version it has by definition) or `unversioned`.

## Checks

The tests in `internal/surface` run with the unit tests. They fail when:

- a version source does not exist or cannot be read;
- the SPEC row names a surface that has no entry, or an entry names a surface that the row does not;
- the OpenAPI document or an SDK has a version other than the release version.

To change the release version, edit `VERSION` and run `make version-sync`. `make version-check` verifies the result.

## Baselines

A baseline is a committed record of a surface. A guard, which is a Go test that runs with the unit tests, compares the code with it and fails on any difference.

| Surface | Baseline in `api/surface` | Test |
|---|---|---|
| Exported Go API | `go-api.txt` | `TestGoAPI` in `internal/surface` |
| gRPC contract | `objstore.protoset` | `TestProto` in `internal/surface` |
| MCP tools: names, arguments, types, allowed values | `mcp-tools.txt` | `TestMCPTools` in `internal/surface` |
| C header: functions and includes | `c-header.txt` | `TestCHeader` in `internal/surface` |
| `objstore` command: commands, arguments, flags, defaults | `command.txt` | `TestCommandSurface` in `cmd/objstore` |

`baseline` in the list names the baseline of the other surfaces that have one.

Run `make surface-update` to record a change, and commit the baselines in the same pull request, so the change shows in review. Under the freeze the target records additions only. It refuses an incompatible change, and also a baseline that is missing or damaged, because it cannot compare it.

The guards do not see:

- the output of the `objstore` command, and values that a flag accepts;
- the results of the MCP tools;
- a baseline edited by hand: only review stops that.
