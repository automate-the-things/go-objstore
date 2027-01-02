package local

import (
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// removeDir removes the empty directory name below root. It never removes
// anything else: unlike Root.Remove, which deletes a file of that name, it
// fails when name is not a directory. The parent is opened through root and
// its path is read back from the handle, so a link cannot lead outside.
func removeDir(root *os.Root, name string) error {
	parent, err := root.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()

	dir, err := handlePath(windows.Handle(parent.Fd()))
	if err != nil {
		return &fs.PathError{Op: "rmdir", Path: name, Err: err}
	}
	path, err := windows.UTF16PtrFromString(dir + `\` + filepath.Base(name))
	if err != nil {
		return &fs.PathError{Op: "rmdir", Path: name, Err: err}
	}
	if err := windows.RemoveDirectory(path); err != nil {
		return &fs.PathError{Op: "rmdir", Path: name, Err: err}
	}
	return nil
}

// handlePath returns the full path of the open file h.
func handlePath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n+1)
	}
}
