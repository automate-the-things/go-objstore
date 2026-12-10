# Provider capabilities

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-10
> Conflicts with this document are defects. Fix them here first.

## Scope

The descriptor a provider returns. It does not replace the optional interfaces; it states them as data so that a caller, a console and the conformance suite read the same answer.

## Acceptance

Every provider returns one capability descriptor (buckets, multipart, lifecycle, archive destination, archive tiers, conditional write, local path, replication), each value agreeing with the optional interfaces it implements; a caller reads the descriptor before it calls, and an operation the descriptor denies returns `ErrNotSupported`. The descriptor names the provider (`local`, `aws`, `gcp`, `azure` or a third party's name) apart from the backend type.

Acceptance: for every shipped provider a test compares each descriptor value with the optional interfaces the provider implements, and calls each denied operation and gets `ErrNotSupported`.
