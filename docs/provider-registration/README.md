# Provider registration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-10
> Conflicts with this document are defects. Fix them here first.

## Scope

How a storage or archive provider is added, by this repository or by another Go module. It covers the registry, the names, the build tags and the command-line and server paths. Out-of-process providers are not offered: another party's storage is reached through the `s3` provider's `endpoint` option.

## Acceptance

A provider is added from another Go module with no edit to this repository: `RegisterStorage`, `RegisterArchiver` and `RegisterBucketManager` are safe for concurrent use and refuse a duplicate name with a typed error; a registration declares whether the type is archive-only or a filesystem-path archiver; the CLI and the servers accept any registered name and pass it its settings and credential handle; a shipped name whose build tag is off returns a typed error that names the tag.

Acceptance: a test module outside the repository registers a provider, opens it through the facade, the CLI and the server, and passes `provider-conformance`.

## Adding a provider

1. Implement `common.Storage` (or `common.Archiver`), and the optional interfaces the provider supports.
2. Return the capability descriptor (`provider-capabilities`).
3. Register it from `init()` in a file behind one build tag named `<provider><service>`.
4. Take its credential from the supplied credential source (`provider-credential-source`).
5. Run the conformance package (`provider-conformance`) in the module's own tests.
6. Link the module into the binary with a blank import.
