# crypto-parameters

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-10
> Conflicts with this document are defects. Fix them here first.

## Scope

Certificate key type, AEAD, KDF and TLS floor as parameters; hybrid groups by default.

## Acceptance

The self-signed development certificate's key type is configuration (default ECDSA P-256) and the dead TLS 1.3 cipher list is removed; backup AEAD, KEK derivation and keyed IDs are recorded identifiers with today's defaults; server and SDK TLS floors are 1.3 unless configuration names 1.2 for a legacy peer, and the key-exchange groups are the stdlib's (hybrid first) unless configured. Acceptance: a backup made with ChaCha20-Poly1305 restores; a gRPC client restricted to TLS 1.2 is refused by default; the server negotiates X25519MLKEM768 with a Go client.
