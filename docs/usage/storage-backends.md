# Using Storage Backends

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

Backend types, the build tag that compiles each one in, and how to pass settings and credentials. Every optional setting is in [../configuration/storage-backends.md](../configuration/storage-backends.md).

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
| `azurearchive` | Azure Blob container, in the default access tier of the account | `azurearchive` | `accountName`, `containerName` | `Secret` holds the storage account key |

A type whose tag is absent from the build is an unknown backend at run time. `make build-cli` and `make build-server` compile every type in; a plain `go build` compiles `local` and `memory` only.

For an S3-compatible, path-style store, use `s3` with `endpoint` and `forcePathStyle` set to `true`.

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

Credentials go in `common.Credentials`, whose `Key` and `Secret` hold protected memory. A credential in the settings map is an error.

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

A key without a backend name goes to `DefaultBackend`. The key-reference rules are in [engineering.md](engineering.md).
