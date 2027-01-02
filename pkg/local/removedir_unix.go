//go:build unix

package local

import (
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// removeDir removes the empty directory name below root. It never removes
// anything else: unlike Root.Remove, which unlinks a file of that name, it
// fails when name is not a directory. The kernel checks both in the same step
// as the removal.
func removeDir(root *os.Root, name string) error {
	parent, err := root.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()

	conn, err := parent.SyscallConn()
	if err != nil {
		return err
	}
	var rmErr error
	if err := conn.Control(func(fd uintptr) {
		rmErr = unix.Unlinkat(int(fd), filepath.Base(name), unix.AT_REMOVEDIR)
	}); err != nil {
		return err
	}
	if rmErr != nil {
		return &fs.PathError{Op: "rmdir", Path: name, Err: rmErr}
	}
	return nil
}
