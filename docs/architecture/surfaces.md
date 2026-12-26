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
- A deprecation period is stated in the release notes.
- The upgrade from the previous release is tested in CI.

The freeze is the platform's version 1 release-candidate freeze. Two points are not decided yet:

- what marks the freeze in this repository, and who sets it;
- how long the deprecation period is.

They are open questions 1 and 2 of [the plan](../plans/325.md).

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

A baseline is a committed record of a surface that a guard compares the code with. `baseline` in the list names where each one goes. No baseline and no guard exists yet; later slices of the plan add them.

The plan sets how a baseline is updated:

- Before the freeze, an incompatible change is made by updating the baseline in the same pull request, so the change shows in review. The Make target `surface-update`, which the plan adds with the first guard, rewrites the baselines.
- After the freeze, the target refuses an incompatible update within a major version.
