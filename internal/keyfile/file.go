package keyfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// newSuffix is added to the path of a key file to name the temporary file of a
// change. Only one process can create that file, so it is the lock too.
const newSuffix = ".new"

// load checks, reads and parses the key file at path.
func load(path string) (*document, error) {
	data, err := read(path)
	if err != nil {
		return nil, err
	}
	return parse(data)
}

// read returns the content of the file at path when it passes the file checks.
// They are made on the open file, so the file that is checked is the file that
// is read.
func read(path string) (data []byte, err error) {
	f, err := openChecked(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	// The size is what was read, not what Stat said: the file may grow.
	data, err = io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, ErrTooLarge
	}
	return data, nil
}

// openChecked opens the file at path for reading when it is a regular file
// that only the process's user has access to. The caller closes it.
func openChecked(path string) (*os.File, error) {
	f, err := openNoFollow(path)
	if err != nil {
		if fi, serr := os.Lstat(path); serr == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return nil, ErrNotRegular
		}
		return nil, err
	}
	if err := checkFile(f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func checkFile(f *os.File) error {
	fi, err := f.Stat()
	switch {
	case err != nil:
		return err
	case !fi.Mode().IsRegular():
		return ErrNotRegular
	case !ownedByProcess(fi):
		return ErrNotOwner
	case fi.Mode().Perm()&0o077 != 0:
		return ErrPermissions
	}
	return nil
}

// writeNew writes doc to a file that does not exist yet. After an error that
// matches ErrNotDurable the file exists.
func writeNew(path string, doc *document) error {
	f, err := createExclusive(path)
	if err != nil {
		return err
	}
	if err := errors.Join(writeDocument(f, doc), f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return syncDir(path)
}

// update replaces the key file at path with what change makes of it. The new
// file is written beside it and renamed over it, so a reader sees the old file
// or the new one. The file is read after the temporary file exists, so two
// changes at the same time cannot lose one of them: the second gives ErrBusy.
// After an error the file is the old one, unless it matches ErrNotDurable.
func update(path string, change func(*document) error) error {
	newPath := path + newSuffix
	f, err := createExclusive(newPath)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s: %w", newPath, ErrBusy)
	}
	if err != nil {
		return err
	}
	err = errors.Join(writeChanged(f, path, change), f.Close())
	if err == nil {
		err = os.Rename(newPath, path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(newPath))
	}
	return syncDir(path)
}

// writeChanged writes the key file at path to f as change makes it.
func writeChanged(f *os.File, path string, change func(*document) error) error {
	doc, err := load(path)
	if err != nil {
		return err
	}
	if err := change(doc); err != nil {
		return err
	}
	return writeDocument(f, doc)
}

func writeDocument(f *os.File, doc *document) error {
	data, err := doc.encode()
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}

// syncDir makes the directory entry of path durable. Its error matches
// ErrNotDurable.
func syncDir(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err == nil {
		err = errors.Join(dir.Sync(), dir.Close())
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	return nil
}
