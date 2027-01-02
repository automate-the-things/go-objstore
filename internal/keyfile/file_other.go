//go:build !unix

package keyfile

import (
	"io/fs"
	"os"
)

func openNoFollow(string) (*os.File, error) {
	return nil, ErrUnsupportedPlatform
}

func createExclusive(string) (*os.File, error) {
	return nil, ErrUnsupportedPlatform
}

func ownedByProcess(fs.FileInfo) bool {
	return false
}
