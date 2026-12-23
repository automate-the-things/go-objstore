module example.com/app

go 1.27.4

require (
	example.com/free v1.0.0 // v1.1 is not tested yet
	example.com/bare v1.0.0 // held:
	// held: this reason is not directly above the line
	// so it holds nothing
	example.com/apart v1.0.0
	// held: v1.1 drops the Foo API
	example.com/above v1.0.0
	github.com/jeremyhahn/go-commit v0.3.1-0.20261001000000-abcdefabcdef
	github.com/jeremyhahn/go-pinned v0.3.1-0.20261001000000-abcdefabcdef // held: the fix has no tag yet
)

require (
	example.com/lagging v1.0.0 // indirect
	example.com/parent v1.0.0 // indirect; held: example.com/above needs v1.0
)
