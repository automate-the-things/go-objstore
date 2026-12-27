module github.com/jeremyhahn/go-objstore/backup

go 1.27.4

toolchain go1.27.5

// The backup agent lives in the go-objstore repository and is built and tested
// against the in-tree Go client SDK and, through it, the in-tree parent module.
replace (
	github.com/jeremyhahn/go-objstore => ..
	github.com/jeremyhahn/go-objstore/api/sdks/go => ../api/sdks/go
)

require (
	github.com/jeremyhahn/go-enclave v0.13.0-alpha // held: the newest alpha that builds on Go 1.27.4, the minimum of docs/SPEC.md; every later one requires Go 1.27.5 (#334)
	github.com/jeremyhahn/go-objstore v0.9.2-alpha.0.20261224155100-77503322a2cb // held: the commit of main that the Go client SDK requires; replaced by the in-repo module .. here; the release moves this version
	github.com/jeremyhahn/go-objstore/api/sdks/go v0.9.0-alpha // held: replaced by the in-repo module ../api/sdks/go; its latest is the current main commit
	golang.org/x/sys v0.51.0
	google.golang.org/grpc v1.86.0
)

require (
	github.com/quic-go/qpack v0.6.0 // indirect
	github.com/quic-go/quic-go v0.66.0 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261208174415-ec42e8b014cb // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
