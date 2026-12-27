# Examples

> **Status: NORMATIVE** · Scope: the programs under `examples/` and how to run them · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

| Directory | Shows | Needs |
|---|---|---|
| `basic-usage/` | Put, get, exists, delete, context, metadata and listing on `local`, and an S3 part | Go |
| `facade-usage/` | The `pkg/objstore` facade with two `local` backends and `backend:key` addressing | Go |
| `lifecycle-policies/` | Delete and archive policies on `local`, and S3 and Glacier parts | Go |
| `storagefs/` | The `pkg/storagefs` filesystem interface | Go |
| `encryption/` | Client-side encryption on an in-memory store, and a configuration with two keys for rotation (no object is re-encrypted). A separate Go module | Go |
| `grpc-client/` | The generated gRPC client | Go, and a gRPC server on `localhost:50051` without TLS |
| `c_client/` | The C library. See [c_client/README.md](c_client/README.md) | Go, a C compiler and `make lib` |

`storagefs/` exits at its first step with a path error: it passes `basePath`, and the `local` backend reads `path`.

## Run

The Go version is the one in `go.mod`. From the repository root:

```bash
go run ./examples/basic-usage
go run ./examples/facade-usage
go run ./examples/lifecycle-policies
```

`encryption/` is run from its own directory:

```bash
cd examples/encryption
go run .
```

For `grpc-client/`, start a server first:

```bash
make build-server
./bin/objstore-server --path /tmp/objstore
```

Then, in another shell:

```bash
go run ./examples/grpc-client
```

Built without tags, the programs write only under `/tmp`.

## S3 and Glacier parts

A build without tags has only the `local` and `memory` backends, and the S3 and Glacier parts print a skip message. Add the tags to include them:

```bash
go run -tags awss3 ./examples/basic-usage
go run -tags "awss3 glacier" ./examples/lifecycle-policies
```

`basic-usage/` connects to an S3 emulator on `http://localhost:4566` and uses the bucket `demo-bucket`. Start the emulator and create the bucket before you run it:

```bash
docker run -d -p 4566:4566 floci/floci
AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test \
  aws --endpoint-url http://localhost:4566 --region us-east-1 s3 mb s3://demo-bucket
```

`lifecycle-policies/` connects to AWS, with credentials from the AWS SDK default chain. It writes lifecycle rules to the buckets named in `main.go`, `my-active-bucket` and `active-data`, names the Glacier vaults `long-term-archive` and `cold-archive`, and creates the directory `/mnt/warm-storage`. Change these names to your own before you run it with the tags.

## C library

```bash
make lib
cd examples/c_client
make example
```

## Related pages

- [Storage backends](../docs/backends/user.md): settings and build tags for each backend
- [Go API](../docs/facade/engineering.md)
- [StorageFS](../docs/storagefs/README.md)
- [Lifecycle](../docs/lifecycle/README.md)
- [Encryption](../docs/encryption/engineering.md)

## License

AGPL-3.0 or a commercial license. See [LICENSE](../LICENSE) and [LICENSE-COMMERCIAL.md](../LICENSE-COMMERCIAL.md).
