// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package local

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// checkWriteName refuses a write to the root-relative name of a key when the
// file has another key already. That is so in two cases. Only the part below
// the root counts, and what does not exist yet is accepted.
//
//   - The directory path of name passes a symbolic link: the file behind it has
//     a key of its own. Reads follow links, and the root itself may be one.
//   - The file system ignores letter case, and an existing directory or file is
//     stored under a name that differs from the one in the key only in case.
//     Unicode normalization is not covered: where the file system takes two
//     encodings of one accented letter for the same name, both are accepted.
//
// Every write of an object or its metadata calls it twice: before it makes or
// reads anything, and again right before the step that places the file. The
// second call and that step are two operations, and another writer can act
// between them. A create that finds its name taken calls it once more, so that
// an entry in other case gets the same answer at every step.
//
// Closed: an object whose name was free at the check does not replace one that
// appears after it. The step is then a hard link, which refuses an existing
// name, and the check runs again (see publishObject).
//
// Not closed:
//
//   - A name that exists at the check, and is removed and stored again in other
//     case before the rename, is still replaced.
//   - On a file system without hard links a put takes a free name with a rename
//     too, and replaces a file that appears there in other case.
//   - The metadata sidecar is always placed with a rename, so one that appears
//     in other case after the check is replaced.
//   - A directory can be moved away and a link to it left under the old name.
//     The write then goes through that link. The root keeps it inside the store.
func (l *Local) checkWriteName(root *os.Root, name string) error {
	lstat := (*os.Root).Lstat
	if l.lstat != nil {
		lstat = l.lstat
	}
	parts := strings.Split(name, string(filepath.Separator))
	path := "."
	for i, part := range parts {
		dir := path
		path = filepath.Join(dir, part)
		info, err := lstat(root, path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		stored, err := storedName(root, lstat, dir, part, info)
		if err != nil {
			return err
		}
		if stored != part {
			return &common.ValidationError{
				Field:   "key",
				Message: fmt.Sprintf("%q of the key is stored as %q, and the file system ignores letter case", part, stored),
			}
		}
		if i == len(parts)-1 {
			return nil
		}
		// Windows reports a directory junction as an irregular file.
		if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return &common.ValidationError{
				Field:   "key",
				Message: fmt.Sprintf("the directory %q of the key is a symbolic link; write to the key of its target", filepath.ToSlash(path)),
			}
		}
		if !info.IsDir() {
			return nil // nothing lies below it, and the write says so itself
		}
	}
	return nil
}

// swapCase returns name with the case of its letters swapped. When name has
// ASCII letters only those change, because a file system that ignores case
// does so for them at least. A name without letters comes back as it is.
func swapCase(name string) string {
	swapped := strings.Map(func(r rune) rune {
		switch {
		case 'a' <= r && r <= 'z':
			return r - 'a' + 'A'
		case 'A' <= r && r <= 'Z':
			return r - 'A' + 'a'
		}
		return r
	}, name)
	if swapped != name {
		return swapped
	}
	return strings.Map(func(r rune) rune {
		if u := unicode.ToUpper(r); u != r {
			return u
		}
		return unicode.ToLower(r)
	}, name)
}

// storedName returns the name under which the directory dir holds the file that
// info, the answer of lstat for name, describes. It differs from name at most
// in case. The directory is read only when lstat finds the same file under the
// swapped name too, so not on a file system that distinguishes case, or when
// the swapped name is too long to look up. Any other error of that lookup,
// except that the name does not exist, is returned: it leaves open whether the
// file is stored in another case.
//
// An exact match wins, as two hard links to one file can differ in case. With
// no match the answer is name: the file is gone again, or the file system
// stores another encoding of the name.
func storedName(root *os.Root, lstat func(*os.Root, string) (fs.FileInfo, error), dir, name string, info fs.FileInfo) (string, error) {
	swapped := swapCase(name)
	if swapped == name {
		return name, nil
	}
	other, err := lstat(root, filepath.Join(dir, swapped))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return name, nil
	case errors.Is(err, syscall.ENAMETOOLONG):
		// Some letters take more bytes in the other case. The swapped name can
		// then not exist, and only the directory tells the stored one.
	case err != nil:
		return "", err
	case !os.SameFile(info, other):
		return name, nil
	}
	d, err := root.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return name, nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	stored := name
	for {
		names, err := d.Readdirnames(256)
		for _, n := range names {
			if n == name {
				return name, nil
			}
			if strings.EqualFold(n, name) {
				stored = n
			}
		}
		if errors.Is(err, io.EOF) {
			return stored, nil
		}
		if err != nil {
			return "", err
		}
	}
}
