# Using Storage Backends

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Backend types, the build tag that compiles each one in, and how to pass settings and credentials. Every setting is under [Settings](#settings).

## Types

| Type | Store | Build tag | Required settings | Credentials |
|---|---|---|---|---|
| `local` | Directory on the host | none | `path` | none |
| `memory` | Process memory, lost on exit | none | none | none |
| `s3` | Amazon S3 or an S3-compatible endpoint | `awss3` | `bucket`; `region` | `Key` and `Secret`, or the AWS default chain when both are unset |
| `gcs` | Google Cloud Storage | `gcpstorage` | `bucket` | Application Default Credentials |
| `azure` | Azure Blob Storage | `azureblob` | `accountName`, `containerName` | `Secret` holds the storage account key |

Archive destinations are write-only and cannot serve as a primary backend:

| Type | Store | Build tag | Required settings | Credentials |
|---|---|---|---|---|
| `local` | Directory on the host | none | `path` | none |
| `glacier` | Amazon S3 Glacier vault | `glacier` | `vaultName`; `region` | AWS default chain |
| `azurearchive` | Azure Blob container, in the account's default access tier | `azurearchive` | `accountName`, `containerName` | `Secret` holds the storage account key |

A type whose tag is absent from the build is an unknown backend at run time. `make build-cli` and `make build-server` compile every type in; a plain `go build` compiles `local` and `memory` only.

For path-style S3-compatible endpoints, use `s3` with `endpoint` and `forcePathStyle` set to `true`.

## Settings

A setting is a string in the settings map. The server binaries pass only `path` ([Configuration](../configuration/README.md#server-backends)).

| Type | Optional setting | Meaning |
|---|---|---|
| `local` | `bucketRoot` | Directory that holds the buckets. |
| `local` | `lifecycleManagerType` | `memory` (default) or `persistent`. |
| `local` | `lifecyclePolicyFile` | Policy file of the persistent manager; default `.lifecycle-policies.json`. |
| `local` | `runLifecycle` | `true` applies the policies in the background. The `persistent` manager ignores it. |
| `s3` | `endpoint` | URL of an S3-compatible service. |
| `s3` | `forcePathStyle` | `true` for path-style requests; read only with `endpoint`. |
| `gcs` | `project` | Project that owns the buckets; needed to create and list buckets. |
| `azure` | `endpoint` | Custom blob endpoint. |
| `azure` | `subscriptionID`, `resourceGroup` | Storage account location for lifecycle policies, which use the Azure management API and its default credential. |
| `azurearchive` | `endpoint` | Custom blob endpoint. |
| `local`, `memory`, `s3`, `gcs`, `azure` | `multipartExpiry` | See [Buckets](../buckets/README.md#settings). |

`local` creates its `path` directory when it is missing. `azurearchive` holds each object in memory while it uploads.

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
