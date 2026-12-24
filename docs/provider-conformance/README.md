# Provider conformance

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-10
> Conflicts with this document are defects. Fix them here first.

## Scope

The one suite every provider passes, in an exported package so that a provider in another module runs it. It replaces the suite under `test/integration/common` and the `internal/uploadtest` package.

## Acceptance

One exported package holds the suite every provider passes: the storage interface, metadata, listing and pagination, cancellation, concurrency, large objects, lifecycle, archive, and one section per capability in the descriptor; a capability the descriptor claims and the suite fails is a failure, and one it denies must return `ErrNotSupported`.

Acceptances:

- **Emulator acceptance**, on every pull request: the suite passes against `local`, `memory` and the emulators (S3, GCS, Azure Blob) inside the CI time budget.
- **Cloud acceptance**, a separately named job: the suite passes against AWS, GCP and Azure with short-lived credentials and removes what it created. It runs only when an account and a cost ceiling are configured; a job with none configured skips and says so, and neither fails nor passes.
