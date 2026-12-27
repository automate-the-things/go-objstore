# go-objstore

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

A Go object storage library: one interface over local disk, memory, Amazon S3, Google Cloud Storage and Azure Blob Storage. It comes with a command-line tool, a C library, client SDKs, and servers for gRPC, REST, QUIC, MCP and a Unix socket.

[![Go Version](https://img.shields.io/badge/go-1.27.4+-blue.svg)](https://go.dev)
[![AGPL-3.0 License](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Commercial License](https://img.shields.io/badge/license-Commercial-green.svg)](LICENSE-COMMERCIAL.md)

What the project covers, and the status of each feature, is in the [specification](docs/SPEC.md).

## Quick start

You need Go 1.27.4 or later, Git and Make.

### Command line

```bash
git clone https://github.com/automate-the-things/go-objstore.git
cd go-objstore
make build-cli

echo "hello" > /tmp/hello.txt
bin/objstore --backend-path /tmp/objstore put /tmp/hello.txt greetings/hello.txt
bin/objstore --backend-path /tmp/objstore list greetings/
bin/objstore --backend-path /tmp/objstore get greetings/hello.txt
```

The last command prints `hello`. Every verb and flag: [CLI](docs/cli/cli.md).

### Server

```bash
make build-server
bin/objstore-server -path /tmp/objstore
```

This serves gRPC on `127.0.0.1:50051` and REST on `127.0.0.1:8080`, without authentication. From a second terminal:

```bash
curl -T /tmp/hello.txt http://127.0.0.1:8080/api/v1/objects/greetings/rest.txt
curl http://127.0.0.1:8080/api/v1/objects/greetings/rest.txt
bin/objstore --server http://127.0.0.1:8080 list greetings/
```

QUIC, MCP and the Unix socket are off until enabled. The server binaries serve the `local` and `memory` backends; to serve a cloud backend, embed a server package in a Go program. See [deployment](docs/servers/user.md), [server settings](docs/servers/README.md) and [authentication](docs/configuration/auth.md).

### Go library

```go
package main

import (
	"context"
	"io"
	"log"
	"os"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

func main() {
	ctx := context.Background()

	err := objstore.Initialize(&objstore.FacadeConfig{
		BackendConfigs: map[string]objstore.BackendConfig{
			"default": {Type: "local", Settings: map[string]string{"path": "/tmp/objstore"}},
		},
		DefaultBackend: "default",
	})
	if err != nil {
		log.Fatal(err)
	}

	if err := objstore.PutWithContext(ctx, "greetings/go.txt", strings.NewReader("hello\n")); err != nil {
		log.Fatal(err)
	}

	reader, err := objstore.GetWithContext(ctx, "greetings/go.txt")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	if _, err := io.Copy(os.Stdout, reader); err != nil {
		log.Fatal(err)
	}
}
```

Save it as `main.go` in an empty directory, then:

```bash
go mod init example.com/hello
go mod tidy
go run .
```

[Getting started](docs/getting-started.md) continues from here.

## Backends

| Backend | Type | Build tag |
|---|---|---|
| Local filesystem | `local` | none |
| Memory | `memory` | none |
| Amazon S3 and S3-compatible endpoints | `s3` | `awss3` |
| Google Cloud Storage | `gcs` | `gcpstorage` |
| Azure Blob Storage | `azure` | `azureblob` |
| Amazon S3 Glacier, archive destination only | `glacier` | `glacier` |
| Azure Blob container, archive destination only | `azurearchive` | `azurearchive` |

The `make` targets compile every backend in. A plain `go build` compiles only those without a tag; add the others with `go build -tags "awss3 gcpstorage"`. Settings and credentials: [storage backends](docs/backends/user.md).

## Features

| Feature | What it does |
|---|---|
| [Facade](docs/facade/engineering.md) | One entry point that validates keys and routes `backend:key` references to several backends. |
| [Buckets and multipart upload](docs/buckets/README.md) | Creates, lists and deletes buckets, and uploads an object in parts. |
| [Lifecycle policies](docs/lifecycle/README.md) | Delete or archive objects by age and prefix. |
| [Replication](docs/replication/README.md) | Copies objects from one backend to another by policy. |
| [StorageFS](docs/storagefs/README.md) | File and directory operations over a backend. A directory read returns at most one listing page, and on `azure` it leaves out subdirectories. |
| [Encryption](docs/encryption/engineering.md) | Wraps a backend so that objects are encrypted at rest. The Go application supplies the cipher and the keys; the CLI and the server binaries have no setting that turns it on. |
| [Server authentication](docs/configuration/auth.md) | Mutual TLS and role-based access control. |
| [Audit logging](docs/audit/architecture.md) | Records storage operations. |
| [Backup agent](docs/backup-agent/README.md) | `objstore-backup`, a separate Go module in `backup/`. |

## Clients

- [SDKs](api/sdks/README.md) for C#, Go, Python, Ruby, Rust and TypeScript, with the install method and transports of each.
- [C library](docs/c-client/README.md): `make lib` writes `bin/libobjstore.so` and `examples/c_client/libobjstore.h`.
- API schemas: [Protocol Buffers](api/proto/objstore.proto) and [OpenAPI](api/openapi/objstore.yaml).

## Documentation

[docs/README.md](docs/README.md) indexes every document. Example programs are in [examples/](examples/README.md).

## Development

| Command | Purpose |
|---|---|
| `make build` | Compile every package, the CLI, the servers and the C library |
| `make test` | Unit tests with the race detector |
| `make integration-test` | Backend, CLI and replication integration tests; needs Docker |
| `make lint` | Linters |
| `make help` | List the targets |

[Testing](docs/testing.md) · [Changelog](CHANGELOG.md) · [Roadmap](ROADMAP.md)

## License

go-objstore is dual-licensed:

- [GNU Affero General Public License v3.0](LICENSE)
- [Commercial license](LICENSE-COMMERCIAL.md), for use without the AGPL's source-disclosure terms: licensing@automatethethings.com

[NOTICE](NOTICE) lists the third-party components and their licenses.

Copyright 2025 Automate The Things, LLC. All rights reserved.

## Support

[Sponsor the project](https://github.com/sponsors/jeremyhahn). For consulting, contact [Jeremy Hahn](https://www.linkedin.com/in/jeremyhahn).
