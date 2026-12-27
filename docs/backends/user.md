# Using Storage Backends

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

Backend types, the build tag that compiles each one in, and how to pass settings and credentials. Every setting is under [Settings](#settings).

## Types

| Type | Store | Build tag | Required settings | Credentials |
|---|---|---|---|---|
| `local` | Directory on the host | none | `path` | none |
| `memory` | Process memory, lost on exit | none | none | none |
| `s3` | Amazon S3 or an S3-compatible endpoint | `awss3` | `bucket`, and `region` unless the AWS environment sets it | `Key` and `Secret`, or the AWS default chain when both are unset |
| `gcs` | Google Cloud Storage | `gcpstorage` | `bucket` | Application Default Credentials |
| `azure` | Azure Blob Storage | `azureblob` | `accountName`, `containerName` | `Secret` holds the storage account key |

Archive destinations are write-only. `glacier` and `azurearchive` cannot serve as a primary backend:

| Type | Store | Build tag | Required settings | Credentials |
|---|---|---|---|---|
| `local` | Directory on the host | none | `path` | none |
| `glacier` | Amazon S3 Glacier vault | `glacier` | `vaultName`, and `region` unless the AWS environment sets it | AWS default chain |
| `azurearchive` | Azure Blob container, in the account's default access tier | `azurearchive` | `accountName`, `containerName` | `Secret` holds the storage account key |

`make build-cli` and `make build-server` compile every type in; `GO_BUILD_TAGS="awss3"` on the `make` command line selects the tags. A plain `go build` compiles `local` and `memory` only.

For an S3-compatible, path-style store, use `s3` with `endpoint` and `forcePathStyle` set to `true`.

## Settings

A setting is a string in the settings map. A backend ignores a setting it does not know, so check the spelling. The server binaries pass only `path` ([Configuration](../configuration/README.md#server-backends)).

| Type | Optional setting | Meaning |
|---|---|---|
| `local` | `bucketRoot` | Directory that holds the buckets; no default. See [Buckets](../buckets/README.md#settings). |
| `local` | `lifecycleManagerType` | `memory` (default) or `persistent`. |
| `local` | `lifecyclePolicyFile` | Policy file of the persistent manager, inside `path`; default `.lifecycle-policies.json`. |
| `local` | `runLifecycle` | `true` applies the policies every hour in the background; default off. The `persistent` manager ignores it. |
| `s3` | `endpoint` | URL of an S3-compatible service; default Amazon S3. |
| `s3` | `forcePathStyle` | `true` for path-style requests; default off, read only with `endpoint`. |
| `gcs` | `project` | Project that owns the buckets; needed to create and list buckets. |
| `azure` | `endpoint` | Blob endpoint; default `https://<accountName>.blob.core.windows.net`. The container name is appended after a `/`. |
| `azure` | `subscriptionID`, `resourceGroup` | Storage account location for lifecycle policies, which use the Azure management API and its default credential. |
| `azurearchive` | `endpoint` | As for `azure`. |
| `local`, `memory`, `s3`, `gcs`, `azure` | `multipartExpiry` | Age after which an open multipart upload counts as aborted; default `168h`. See [Buckets](../buckets/README.md#settings). |

`local` creates its `path` directory when it is missing. No backend creates or checks its cloud bucket, container or vault when it is configured. `azurearchive` holds each object in memory while it uploads; `glacier` holds one part of 16 MiB and stores the object key as the archive description.

```go
storage, err := factory.NewStorage("s3", map[string]string{
	"region":         "us-east-1",
	"bucket":         "data",
	"endpoint":       "https://s3.example.com:9000",
	"forcePathStyle": "true",
}, common.Credentials{})
```

## Create a backend

```go
import (
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

storage, err := factory.NewStorage("s3", map[string]string{
	"region": "us-east-1",
	"bucket": "example-bucket",
}, common.Credentials{})
```

Credentials go in `common.Credentials`, whose `Key` and `Secret` hold protected memory. A credential in the settings map is an error. See [Credentials](README.md#credentials).

`factory.NewArchiver` takes the same arguments and creates an archive destination. Match the errors with `errors.Is`:

| Error | Cause |
|---|---|
| `factory.ErrUnknownBackend`, `factory.ErrUnknownArchiver` | The type does not exist, or its build tag is absent |
| `factory.ErrArchiveOnlyBackend` | `NewStorage` got `glacier` or `azurearchive` |
| `common.ErrPathNotSet`, `common.ErrBucketNotSet`, `common.ErrVaultNotSet` | The required setting of `local`, of `s3` or `gcs`, or of `glacier` is missing |
| `common.ErrAccountNotSet` | `azure` or `azurearchive` has no `accountName`, `containerName` or `Secret` |
| `common.ErrInvalidLifecycleManagerType` | `lifecycleManagerType` is not `memory` or `persistent` |
| `common.ErrInvalidArgument` | `multipartExpiry` is set but is not a positive duration, or the settings hold a credential |

## Several backends

```go
err := objstore.Initialize(&objstore.FacadeConfig{
	BackendConfigs: map[string]objstore.BackendConfig{
		"hot":  {Type: "s3", Settings: map[string]string{"region": "us-east-1", "bucket": "example-hot"}},
		"cold": {Type: "local", Settings: map[string]string{"path": "/srv/cold"}},
	},
	DefaultBackend: "hot",
})
err = objstore.PutWithContext(ctx, "cold:reports/2026.csv", reader)
```

A key without a backend name goes to `DefaultBackend`. The key-reference rules are in [Facade](../facade/engineering.md#name-a-backend).
