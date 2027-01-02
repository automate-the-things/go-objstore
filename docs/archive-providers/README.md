# Archive Providers

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-28
> Conflicts with this document are defects. Fix them here first.

`glacier` and `azurearchive` are archive destinations only. They implement `common.Archiver` and not `common.Storage`, so `factory.NewStorage` refuses them with `factory.ErrArchiveOnlyBackend`. Create one with `factory.NewArchiver`.

| Type | Service | Build tag | Credentials |
|---|---|---|---|
| `glacier` | Amazon S3 Glacier vault | `glacier` | AWS default chain |
| `azurearchive` | Azure Blob container, in the account's default access tier | `azurearchive` | `Secret` holds the storage account key |

go-objstore has no call that reads an object back from either. Restore it with the provider's own tools.

| Topic | Page |
|---|---|
| Settings | [Using storage backends](../backends/user.md#types) |
| Passing credentials | [Credentials](../backends/README.md#credentials) |
| Policies that archive objects | [Lifecycle](../lifecycle/README.md) |
