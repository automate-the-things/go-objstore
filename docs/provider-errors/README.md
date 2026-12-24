# Provider errors

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-10
> Conflicts with this document are defects. Fix them here first.

## Scope

The mapping from provider SDK errors to this repository's sentinels.

## Acceptance

Every shipped provider maps its SDK's not-found, already-exists, permission, authentication, throttling and unavailable errors to the `common` sentinels, keeping the SDK error in the chain; the conformance suite checks the mapping on each provider; no exported identifier carries a provider SDK type.

Acceptance: the `provider-conformance` errors section passes on every shipped provider against `memory` and the emulators on every pull request, `errors.Is` and `errors.As` both hold for each mapped error, and an exported-API check finds no provider SDK type.
