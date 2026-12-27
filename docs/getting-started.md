# Getting started

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

From a clone to a stored object with the command line, a server and the Go library. Each part works without the others, except that the server part uses files and binaries from the first.

## Prerequisites

- Go 1.27.4 or later, Git and Make.
- `curl`, for the server part.

## Store an object from the command line

```bash
git clone https://github.com/automate-the-things/go-objstore.git
cd go-objstore
make build-cli

echo "hello" > /tmp/hello.txt
bin/objstore --backend-path /tmp/objstore put /tmp/hello.txt greetings/hello.txt
bin/objstore --backend-path /tmp/objstore list greetings/
bin/objstore --backend-path /tmp/objstore get greetings/hello.txt
bin/objstore --backend-path /tmp/objstore get greetings/hello.txt /tmp/copy.txt
```

The first `get` prints `hello`; the second writes it to `/tmp/copy.txt`. The directory is created when it does not exist. Without `--backend-path` the CLI uses `./storage`. The `local` backend also logs a line for each operation to standard error.

## Start a server and call it

```bash
make build-server
bin/objstore-server -path /tmp/objstore
```

The server runs in the foreground until Ctrl-C. It serves gRPC on `127.0.0.1:50051` and REST on `127.0.0.1:8080`, without authentication. From a second terminal in the same directory:

```bash
curl http://127.0.0.1:8080/health
curl -T /tmp/hello.txt http://127.0.0.1:8080/api/v1/objects/greetings/rest.txt
curl http://127.0.0.1:8080/api/v1/objects/greetings/rest.txt
curl "http://127.0.0.1:8080/api/v1/objects?prefix=greetings/"
curl -X DELETE http://127.0.0.1:8080/api/v1/objects/greetings/rest.txt
```

The CLI calls the same server over REST or gRPC:

```bash
bin/objstore --server http://127.0.0.1:8080 list greetings/
bin/objstore --server 127.0.0.1:50051 --server-protocol grpc get greetings/hello.txt
```

Before the server listens on anything but loopback, set up [authentication and TLS](configuration/auth.md).

## Use the Go library

Save this as `main.go` in an empty directory:

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

func main() {
	if err := run(context.Background()); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	err := objstore.Initialize(&objstore.FacadeConfig{
		BackendConfigs: map[string]objstore.BackendConfig{
			"default": {Type: "local", Settings: map[string]string{"path": "/tmp/objstore"}},
		},
		DefaultBackend: "default",
	})
	if err != nil {
		return err
	}

	if err := objstore.PutWithContext(ctx, "greetings/go.txt", strings.NewReader("hello\n")); err != nil {
		return err
	}

	reader, err := objstore.GetWithContext(ctx, "greetings/go.txt")
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	if _, err := io.Copy(os.Stdout, reader); err != nil {
		return err
	}

	keys, err := objstore.ListWithContext(ctx, "greetings/")
	if err != nil {
		return err
	}
	fmt.Println(keys)

	if err := objstore.DeleteWithContext(ctx, "greetings/go.txt"); err != nil {
		return err
	}
	if _, err := objstore.GetWithContext(ctx, "greetings/go.txt"); !errors.Is(err, common.ErrKeyNotFound) {
		return fmt.Errorf("expected a missing key, got: %w", err)
	}
	return nil
}
```

```bash
go mod init example.com/hello
go mod tidy
go run .
```

Call `Initialize` once, at startup. Later calls do nothing and return the result of the first.

## Use a cloud backend

Change the backend type and settings, and compile the backend in with its build tag:

```go
"default": {Type: "s3", Settings: map[string]string{"region": "us-east-1", "bucket": "example-bucket"}},
```

```bash
go run -tags awss3 .
```

With no credentials in the configuration, S3 uses the AWS default credential chain. The types, tags, settings and credentials of every backend are in [storage backends](backends/user.md).

## If it fails

| Message | Cause |
|---|---|
| `unknown backend type` | The binary was built without the backend's build tag, or the type is misspelled. |
| A setting error for `path`: `must be set when backend is local` | The server was started without `-path`. |
| `key contains invalid characters` from the library, `invalid request` from a server | Keys use letters, digits, `-`, `_`, `.` and `/`. A server also answers `invalid request` for other invalid input. |

## Next

- [User guide](facade/user.md): common tasks and troubleshooting
- [CLI](cli/cli.md): every verb and flag
- [API](servers/api.md): every operation on each transport
- [Deployment](servers/user.md): binaries, container image and systemd unit
- [Documentation index](README.md)
