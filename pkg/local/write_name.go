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
	"path/filepath"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// checkWriteName refuses a write to the root-relative name of a key when the
// directory path of name passes a symbolic link: the file behind it has a key
// of its own. Only the part below the root counts, the root itself may be a
// link. Reads follow links. What does not exist yet is accepted.
//
// Every write of an object or its metadata calls it twice: before it makes or
// reads anything, and again right before the step that places the file. The
// second call and that step are two operations. Between them another process
// can still move a directory away and leave a link to it under the old name,
// and the write then goes through that link. The root keeps it inside the
// store in any case.
func (l *Local) checkWriteName(root *os.Root, name string) error {
	parts := strings.Split(name, string(filepath.Separator))
	path := ""
	for i, part := range parts {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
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
