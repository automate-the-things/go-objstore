# Protected Memory

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Through the entry points on this page, go-objstore holds keys, passphrases and
credentials in protected memory and wipes them on release. Copies outside its
control remain at a few boundaries; see
[Residual plain-memory boundaries](#residual-plain-memory-boundaries).

The primitive is the memory enclave from
[`github.com/jeremyhahn/go-enclave`](https://github.com/jeremyhahn/go-enclave):
a region of locked, zeroized memory that go-enclave maps itself. The bytes sit
on `mlock`'d pages (never paged to swap), fenced by inaccessible guard pages,
preceded by a random canary, and wiped when the enclave is destroyed. Material
whose size is an exact multiple of the page size leaves no room for the canary
and has only the guard pages. On Linux
the pages are also marked `MADV_DONTDUMP`, which keeps them out of core dumps,
and `MADV_DONTFORK`, so a forked child has no mapping there. The enclave's
concrete type is internal to go-enclave: `NewMemory` hands it out as an `enclave.ByteAccess`, and
that interface is what this repository holds and passes around.

Process-wide hardening is separate. go-enclave's `HardenProcess` lowers
`RLIMIT_CORE` and, on Linux, marks the process non-dumpable. Importing the
module does not do this, and no binary or package in this repository calls it:
an application that wants it calls `HardenProcess` from its main package.

**go-enclave is the normative source for the mechanism.** This page specifies
how this repository uses it: the borrow discipline below is the contract its own
call sites honour.

```go
import "github.com/jeremyhahn/go-enclave"

e, err := enclave.NewMemory(keyPEM) // keyPEM is wiped
if err != nil {
    return err
}
defer func() { _ = e.Destroy() }() // wipes first; a refused release is retried by WipeAll

err = e.WithBytes(func(key []byte) error {
    cert, err := tls.X509KeyPair(certPEM, key)
    ...
})
```

## Lifetime and concurrency

`Destroy` wipes and **unmaps** the pages. A borrow that outlives it is not a
stale read, it is a read of unmapped memory — the process faults, and no error
is returned to catch. Swapping the buffer handle under an atomic would keep
`IsAlive` honest and still leave the borrower on freed memory, so the
discipline is a lock over the whole access, not a flag:

- `WithBytes`, `EqualTo`, `Size`, `IsAlive` and `String` hold the
  enclave's read lock across the entire access. String material comes
  in as `NewMemory([]byte(s))` and is read through `WithBytes`.
- `Destroy` takes the write lock, so it **blocks** until every in-flight borrow
  has returned. It never wipes memory a reader is still holding.
- There is no process-wide coordination and no shared purge lock. Because
  go-enclave maps its own memory, nothing in the process can unmap an enclave it
  does not own: an allocation that hits the `RLIMIT_MEMLOCK` ceiling fails only
  itself, returning `ErrLockedMemoryUnavailable`, and every other live enclave
  keeps its pages.
- `fn` passed to `WithBytes` must not call any method of the **same** enclave: the
  read lock is held for the duration of the call, so a nested `Destroy`
  deadlocks and a nested read deadlocks whenever a `Destroy` is already waiting
  for the write lock. It **may** construct, destroy or borrow **other** enclaves
  — there is no shared purge lock to forbid it.
- `ByteAccess` has no accessor that returns a slice outliving the lock. Every
  read is a `WithBytes` borrow.
- An enclave built by `NewMemory` is frozen (read-only): a write through
  the `WithBytes` view faults. `EqualTo` returns `(bool, error)` — a destroyed
  enclave is `ErrEnclaveDestroyed`, never a bare `false`.
- `Destroy` never panics. It returns `nil` or one of these errors:
  - `ErrEnclaveCorrupted`: the guards were overwritten. The material was wiped.
  - `ErrLockedMemoryUnavailable`: the release was refused. The next `Destroy` or
    `WipeAll` retries it.
  - `ErrReleasedWithoutWipe`: the pages could not be made writable, so they were
    unmapped without a wipe.

  `cli.Config.Destroy` and `adapters.TLSConfig.Destroy` return it, and
  `cli.Config.SetBackendKeyEnclave` / `SetBackendSecretEnclave` return the
  report of the enclave they replaced. Both `Destroy` methods drop their handles
  whatever the result: a second call returns `nil`, and only `WipeAll` retries a
  refused release. The fluent `TLSConfig.With*` setters have
  no error to return, so the config keeps it and `TLSConfig.Destroy` returns it.
- `enclave.WipeAll` destroys every enclave of the process and retries refused
  releases. It skips and counts an enclave that is still borrowed when its
  context ends. No binary or package in this repository calls it: an application
  that wants it calls `WipeAll` from its main package at shutdown.

## Selecting the protected path removes the plain copy

Choosing an enclave does not merely change which field is authoritative — it
zeroizes the one it supersedes. `TLSConfig.WithServerKeyEnclave` wipes and
clears `ServerKeyPEM`, and the `cli.Config` setters clear `BackendKey` /
`BackendSecret`, so a caller that sets both
does not leave a complete private key or credential resident in ordinary heap
memory for the object's lifetime. `Build` ignoring the old copy is not the same
as the old copy being gone.

`TLSConfig` carries three mutually exclusive server-key sources — enclave, PEM
and files — and `Build` ranks the enclave first, so each setter selects exactly
one and clears the rest. Reconfiguring a config that already holds an enclave
destroys it; without that, a later `WithServerCertFiles` or `WithServerCertPEM`
would leave the old enclave attached and `Build` would keep serving the
superseded key, which is a certificate rotation that appears to have happened
and has not.

`WithServerCertPEM` copies the key it is handed, so the config owns its plain
copy outright: replacing or destroying a source wipes only memory this
repository allocated, never the caller's array, and a replacement that aliases
the value being replaced cannot be zeroized on its way in. A caller holding its
own copy is responsible for wiping it. A caller that assigns the `ServerKeyPEM`
field directly shares its array with the config, and replacing or destroying the
source wipes that array.

## Fail-closed on the credential path

Once an enclave has been selected for a credential or key, it is the **only**
source for it. A destroyed enclave reports `ErrEnclaveDestroyed`; it never
falls back to the deprecated plain field beside it.

This matters because an enclave can be destroyed independently of the code
reading it — an explicit `Destroy` during credential rotation — after which the plain field beside it may still hold a stale value.
If a fallback read that field, it would silently authenticate with unprotected
material the caller believed it had replaced.

- `cli.Config.Credentials` returns a `*cli.CredentialUnavailableError`
  wrapping `ErrEnclaveDestroyed`, so the command context is never built from
  an unreadable credential.
- `Configure` of `s3`, `azure` and `azurearchive`, the backends that read a
  credential handle, does the same: a `Credentials`
  handle that is destroyed or holds no material fails with
  `*common.CredentialUnavailableError`. A new backend is left unconfigured. A
  backend that was configured before keeps its earlier client and credential, so
  discard it after a failed `Configure`.
  The SDK default credential chain is never substituted for a credential that
  was supplied but is unusable.
- `adapters.TLSConfig.Build` returns `ErrEnclaveDestroyed` rather than serving
  TLS from `ServerKeyPEM`.

This covers an enclave destroyed through its own handle. `cli.Config.Destroy`
and `adapters.TLSConfig.Destroy` also remove the handle and the plain field, so
the object then holds no credential at all: `Credentials` returns no handles and
no error, and an `s3` backend configured with them uses the SDK default chain.
`Build` returns `ErrInvalidCertificate`. Do not use either object after
`Destroy`.

The deprecated plain fields are still read normally when **no** enclave was
ever set; the rule closes a fallback, not the compatibility path.

## Naming

The mechanism is the memory enclave — a region of locked memory — and this
repository's names come from it (`WithServerKeyEnclave`, `BackendKeyEnclave`).
The handle type is go-enclave's `ByteAccess`, built by `NewMemory` and read with
`WithBytes`.

`Secret` is deliberately **not** used: in this codebase it already means a
configuration value and a secret *reference*, so a reader cannot tell which is
meant. `SecureString`, `SecureBytes` and `ProtectedBuffer` are likewise not
used. One vocabulary makes an audit a `grep`.

## FIPS

A memory enclave performs no cryptography. It maps, locks and wipes memory; the
only cryptographic primitive anywhere near it is `crypto/rand` filling the guard
canary. `make test-fips` runs this repository's tests with the FIPS setting of
the Go cryptographic module.

## Failure behavior

`mlock` is bounded by `RLIMIT_MEMLOCK`. When the kernel refuses to map or lock
the pages — most often at that ceiling — `NewMemory` releases whatever it
had already taken and returns a `*LockedMemoryError`. Its `Cause` is the error
of the system call that failed, which is what separates a
memlock ceiling from any other allocation failure. Callers match the
`ErrLockedMemoryUnavailable` sentinel, which `errors.Is` reports for every
`LockedMemoryError`; the struct is diagnostic, not contract. The failure touches
only the allocation that hit the ceiling: because go-enclave owns its mapping and
nothing can purge it, enclaves elsewhere in the process are unaffected.
Deployments that hold many enclaves should raise `RLIMIT_MEMLOCK`
accordingly.

`NewMemory` returns `ErrEmptyEnclave` for empty data.

The ownership contract holds on that path too: `NewMemory` wipes the
caller's slice before **every** return, failures included — so even on the
mapping-failure path, where nothing was copied out, the secret does not survive
in the caller's memory on precisely the resource-exhaustion case this handling
exists for.

## Protected entry points

The plain-memory entry points are deprecated. Use the protected ones.

| Site | Deprecated (plain) | Protected replacement |
|---|---|---|
| `adapters.TLSConfig` server key | `ServerKeyPEM`, `WithServerCertPEM` | `WithServerKeyEnclave`, `ServerKeyEnclave`, `Destroy` |
| `cli.Config` backend credentials | `BackendKey`, `BackendSecret`, credentials from `GetConfig` | `GetConfigProtected`, `SetBackendKeyEnclave`, `SetBackendSecretEnclave`, `SetBackendKeyFromString`, `SetBackendSecretFromString`, `Destroy` |

Where both are set, the enclave wins. The `objstore` CLI loads its configuration
with `GetConfigProtected`, and `TLSConfig.Build` reads a key file into an enclave
rather than through `tls.LoadX509KeyPair`. Two server listeners do not go
through `TLSConfig`; see
[Residual plain-memory boundaries](#residual-plain-memory-boundaries).

The backup agent holds the passphrase, the key-encryption key, the data key and
the keys derived from it in enclaves. See [Backup Agent](../backup-agent/README.md#keys).

**What "protected" claims, and what it does not.** These entry points protect
*custody within this repository*: between the boundaries listed below, a
credential lives only in locked, zeroized memory and is never held as a plain
string in a struct for the process lifetime, which is exactly what the
deprecated fields did. They are not end-to-end protection. The backend copies
a credential out of its handle to build the vendor SDK credential, and the SDK
retains its own copy for the SDK's lifetime; `Config.Destroy` wipes the
enclaves and cannot reach the SDK's copy. Read the boundary list as part of the
guarantee, not as a footnote to it.

## Residual plain-memory boundaries

A plain copy exists at each of these boundaries. Most are with APIs this
repository does not own:

- **Backend `Configure(settings, common.Credentials)` — the vendor
  SDK keeps a copy.** `Configure` takes the credential as
  a go-enclave handle (`common.Credentials{Key, Secret enclave.ByteAccess}`);
  plain settings stay in the `map[string]string`, and a credential found there
  (`accessKey`, `secretKey`, `accountKey`, `sasToken`, ...) is rejected with
  `*common.CredentialSettingError`. `cli.Config` hands its own handles to
  `Configure` and puts no credential in `StorageSettings()`. A backend borrows
  the handle through `Credentials.Open` only for the length of the call that
  builds the SDK credential, zeroizes its copy, and keeps neither the handle
  nor the bytes: no backend struct has a field of type `enclave.ByteAccess` or
  `common.Credentials`, which `TestBackendsHoldNoCredentialHandle` enforces.
  **Residual:** `credentials.NewStaticCredentials` (`pkg/s3`) and
  `azblob.NewSharedKeyCredential` (`pkg/azure`, `pkg/azurearchive`) take
  `string` arguments, so one transient string copy exists while the SDK
  credential is built, and the SDK keeps its own copy for the lifetime of the
  client it configures (the Azure backend also keeps the
  `*azblob.SharedKeyCredential`). Strings cannot be wiped and the SDKs are not
  ours to change; destroying the enclave removes the custody copy, not the
  SDK's. `pkg/gcs` and `pkg/glacier` ignore the handles and authenticate
  through the vendor SDK's own chain.
- **Server archive `DestinationSettings` and the C library — handle inside the
  process, plain string on the wire.** The REST, gRPC, QUIC, unix and MCP
  servers accept archive credentials in `destination_settings`. At the API boundary
  `factory.NewArchiverFromWireOpts` moves the
  access key, secret key and account key out of the map into go-enclave handles,
  builds the
  archiver with `Configure(settings, creds)` (the settings it sees hold no
  credential), and destroys the handles when the call returns. A SAS token or a
  session token has no handle: it stays in the settings and `Configure` refuses
  it with `*common.CredentialSettingError`. The C library's
  `ObjstoreNewStorageWithCredentials` does the same for the key and secret
  buffers it is given. **Residual:** the JSON or protobuf decoder (or the
  caller's C buffer) holds the value before it reaches the handle, and Go
  cannot wipe a decoded `string`; the library zeroizes only its own copies, and
  the C caller must wipe its buffers.
- **Replication policies** — a policy must not hold a credential.
  `AddPolicy` refuses a policy whose settings carry one. The check does not run
  on a policy file that is loaded: a credential that is already in the file stays
  there, and every sync of that policy fails with
  `*common.CredentialSettingError`. Instead the embedding application supplies a
  `replication.CredentialProvider` when it constructs the replication manager
  (`replication.WithCredentialProvider`, or `ReplicationConfig.CredentialProvider`
  on the facade). For each sync the manager asks it for one handle per target,
  passes the handle to `Configure` and destroys it when that backend is
  configured. The provider is never persisted, a provider failure fails that
  sync with `*replication.CredentialProviderError`, and a nil provider
  gives the backend no handles: `s3` uses the SDK default chain, and `azure`
  fails with `common.ErrAccountNotSet` because it needs the account key. That error's message leaves out the provider's error text,
  but `Unwrap` returns the provider's error, so a provider must not put a
  credential in it.
- **Flag and configuration parsing** — cobra and viper hand out `string`
  values, which cannot be wiped. An unprotected copy therefore stays in the
  parser for as long as the application keeps it. The `objstore` CLI keeps its
  parser until the process ends.
- **Key files read by `TLSConfig.Build`** — the PEM is read into an ordinary
  buffer, which is wiped when the key moves into the enclave.
- **gRPC and QUIC listener key files** — the gRPC server, when it runs without
  the `auth` section, and the QUIC server load their key file with
  `tls.LoadX509KeyPair`, which reads the PEM into ordinary memory.
- **Go client SDK** — the REST, gRPC, QUIC and MCP clients in `api/sdks/go`
  load a client key file the same way, and a bearer token is a plain `string` in
  `ClientConfig`.
- **Backup agent** — PBKDF2 takes the passphrase as a `string`, so a transient
  copy exists while a key is derived. A derived or unwrapped key is in an
  ordinary buffer until it moves into its enclave, which wipes the buffer. The
  expanded AES key schedule and the HMAC key state live in ordinary memory while
  they are in use. A bearer token is a plain `string`
  in the client SDK configuration.
- **`crypto/tls` and `crypto/x509`** — `tls.X509KeyPair` parses the enclaved
  PEM into a `crypto.PrivateKey` held in the returned `tls.Certificate`, and
  the private parameters then live in ordinary, pageable Go heap
  memory for the lifetime of the `tls.Config`. Destroying the enclave removes
  the PEM encoding, not the parsed key. Go's TLS stack signs with an in-heap
  `crypto.Signer`; only a signer backed by a KMS or HSM would avoid that, and
  `TLSConfig` has no option for one. What the enclave buys is that the key spends its life
  at rest in locked memory and is exposed to the parser for the duration of
  one call, instead of sitting in a plain `[]byte` field for the process
  lifetime.
