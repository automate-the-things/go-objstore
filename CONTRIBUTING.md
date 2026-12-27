# Contributing

## Generated protobuf code

After a change to `api/proto/objstore.proto`, run `make generate-proto` and commit the `.pb.go` files with it.
Run `make proto-check` to compare the committed files with the `.proto` file: it changes no tracked file and fails when they differ.
Both targets download pinned versions of `protoc` and its plugins into `bin/proto-tools` on the first run.
