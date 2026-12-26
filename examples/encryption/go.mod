module github.com/jeremyhahn/go-objstore/examples/encryption

go 1.27.4

toolchain go1.27.5

require github.com/jeremyhahn/go-objstore v0.9.1-alpha // held: replaced by the in-repo module ../..; the release does not tag this example

require (
	github.com/jeremyhahn/go-enclave v0.13.0-alpha // indirect; held: the newest alpha that builds on Go 1.27.4, the minimum of docs/SPEC.md; every later one requires Go 1.27.5 (#334)
	golang.org/x/sys v0.51.0 // indirect
)

replace github.com/jeremyhahn/go-objstore => ../..
