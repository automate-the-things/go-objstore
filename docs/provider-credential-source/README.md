# Provider credential source

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-10
> Conflicts with this document are defects. Fix them here first.

## Scope

How a provider obtains the credential for its own calls. The credential source is supplied by the embedding application; this repository imports no key service.

## Acceptance

A provider takes its credential from a credential source the embedding application supplies, as replication targets already do, so a deployment runs with workload identity or a go-xkms-held credential and no static key in configuration; every shipped provider honours the source (`gcs` and `glacier` take it as `s3` does; `azure` and `azurearchive` accept a token credential as well as a shared key), and a static key remains one implementation of the source.

Acceptances:

- **Emulator acceptance**, on every pull request: each shipped provider, configured with no static key, completes the `provider-conformance` storage section against its emulator with its credential taken only from a supplied source that records each call.
- **Cloud acceptance**, in the cloud job of `provider-conformance`: each cloud provider authenticates by the provider's workload identity with no static key. It runs only when an account and a cost ceiling are configured.
