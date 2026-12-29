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
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
)

// shortName matches the names that Windows gives a file beside its long name, such
// as REPORT~1.TXT.
var shortName = regexp.MustCompile(`^[^.]{1,6}~[0-9]{1,6}(\.[^.]{0,3})?$`)

// diskNames returns the files of the root as the disk names them.
func (l *Local) diskNames(root *os.Root) fs.FS {
	if l.names != nil {
		return l.names(root)
	}
	return root.FS()
}

// storedKey returns the key of the object that key leads to. It differs from key when
// that is the short name of a file with a long one. The metadata and the lock of the
// object belong to the long name, so a call replaces its key before it uses either.
// The long name has to be valid as a key too.
func (l *Local) storedKey(root *os.Root, key string) (string, error) {
	dir, base := path.Split(filepath.ToSlash(rootName(key)))
	if !shortName.MatchString(base) {
		return key, nil
	}
	names := l.diskNames(root)
	named, err := fs.Lstat(names, dir+base)
	if errors.Is(err, fs.ErrNotExist) {
		return key, nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to find the long name of %q: %w", key, err)
	}
	entry, err := findEntry(names, path.Clean(dir), base, named)
	if err != nil {
		return "", fmt.Errorf("failed to find the long name of %q: %w", key, err)
	}
	if entry == base {
		return key, nil
	}
	long := dir + entry
	return long, l.validateKey(long)
}
