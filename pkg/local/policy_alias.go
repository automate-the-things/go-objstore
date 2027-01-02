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
	"strings"

	"github.com/jeremyhahn/go-objstore/internal/policyname"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// policyDir is the directory in the store's root that holds the lifecycle
// policy files with a custom name.
const policyDir = common.TempFilePrefix + policyname.Dir

// belowPolicyFile reports whether key lies below the name of one of the policy
// files. common.ValidateKey accepts such a key, and a store without files takes
// it. Here it would make a directory where the policy file belongs.
func belowPolicyFile(key string) bool {
	segments := policyname.Segments(key)
	return len(segments) > 1 &&
		(common.SameKey(segments[0], common.LifecyclePolicyFile) || common.SameKey(segments[0], common.ReplicationPolicyFile))
}

// policyAliasError refuses a key that a link in the store leads to a policy
// file.
func policyAliasError(key string) error {
	return &common.ValidationError{
		Field:   fieldKey,
		Message: fmt.Sprintf("key %q leads to the place of a policy file", key),
	}
}

// refusePolicyAlias returns an error when key leads through a link to the place
// of a policy file, or below the name of one. common.ValidateKey sees only how
// a key is spelled. It is asked before anything is created for the key;
// openObjectDir asks again for the directory that a change goes to.
//
// A root that cannot be opened, and a directory of the key that is not there or
// cannot be read, are passed over: the call that opens them reports that.
func (l *Local) refusePolicyAlias(key string) error {
	root, unopened := l.fsRoot()
	if unopened != nil {
		return nil
	}
	dirs, err := policyDirs(root)
	if err != nil {
		return err
	}
	name := rootName(key)
	for name != "." {
		dir, base := filepath.Dir(name), filepath.Base(name)
		if len(dirs) > 0 || l.hasPolicyName(base) {
			if info, err := root.Stat(dir); err == nil && l.isPolicyPlace(root, dirs, info, base) {
				return policyAliasError(key)
			}
		}
		name = dir
	}
	return nil
}

// openObjectDir opens the directory of key's data file, for a write or a removal
// of the object's files in it. It refuses a directory where the name of the key
// is the place of a policy file, however the key spells the directory. The
// caller changes files through the returned root only, so a link that changes
// meanwhile leads nowhere else, and closes it.
func (l *Local) openObjectDir(root *os.Root, key string) (*os.Root, error) {
	name := rootName(key)
	dir, err := root.OpenRoot(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	info, err := dir.Stat(".")
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	dirs, err := policyDirs(root)
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	if l.isPolicyPlace(root, dirs, info, filepath.Base(name)) {
		return nil, errors.Join(policyAliasError(key), dir.Close())
	}
	return dir, nil
}

// policyFiles returns the names of the policy files this store knows, below its
// root and slash-separated.
func (l *Local) policyFiles() []string {
	files := []string{common.LifecyclePolicyFile, common.ReplicationPolicyFile}
	if l.policyFile != "" {
		files = append(files, l.policyFile)
	}
	return files
}

// hasPolicyName reports whether base is the base name of a policy file, in any
// letter case.
func (l *Local) hasPolicyName(base string) bool {
	for _, file := range l.policyFiles() {
		if strings.EqualFold(base, path.Base(file)) {
			return true
		}
	}
	return false
}

// isPolicyPlace reports whether base in the directory info is the place of a
// policy file: one this store knows, or any name in one of dirs, which
// policyDirs returned.
func (l *Local) isPolicyPlace(root *os.Root, dirs []fs.FileInfo, info fs.FileInfo, base string) bool {
	if containsDir(dirs, info) {
		return true
	}
	for _, file := range l.policyFiles() {
		if !strings.EqualFold(base, path.Base(file)) {
			continue
		}
		if at, err := root.Stat(filepath.FromSlash(path.Dir(file))); err == nil && os.SameFile(at, info) {
			return true
		}
	}
	return false
}

// policyDirs returns policyDir and every directory below it, also one that a
// link in it names. The policy file of a store with other settings can be in any
// of them, so no object belongs there.
//
// It is an error when a link leads one of them back to the store's root. A
// policy file would then have the name of an object, and only a store with the
// same settings could tell the two apart. Until the link is gone, every call on
// an object or on the policies fails.
func policyDirs(root *os.Root) ([]fs.FileInfo, error) {
	top, unreachable := root.Stat(policyDir)
	if unreachable != nil {
		return nil, nil // no store can open a policy file there
	}
	self, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	var dirs []fs.FileInfo
	var add func(name string, info fs.FileInfo) error
	add = func(name string, info fs.FileInfo) error {
		if os.SameFile(info, self) {
			return fmt.Errorf("%w: the directory %q for lifecycle policy files leads back to the root of the store: remove the link",
				common.ErrInvalidArgument, name)
		}
		if !info.IsDir() || containsDir(dirs, info) {
			return nil
		}
		dirs = append(dirs, info)
		entries, err := fs.ReadDir(root.FS(), name)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("looking for lifecycle policy files: %w", err)
		}
		for _, entry := range entries {
			if !entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
				continue
			}
			below := path.Join(name, entry.Name())
			info, err := root.Stat(filepath.FromSlash(below))
			if err != nil {
				continue // removed, or a link that leads nowhere in the store
			}
			if err := add(below, info); err != nil {
				return err
			}
		}
		return nil
	}
	if err := add(policyDir, top); err != nil {
		return nil, err
	}
	return dirs, nil
}

// makePolicyFileDir makes the directory dir of a policy file, after it checked
// that no policy directory leads back to the store's root. Every open of a
// policy file or of its lock file asks it, so a link that comes later counts too.
func (lfs *localFileSystem) makePolicyFileDir(dir string) error {
	if _, err := policyDirs(lfs.root); err != nil {
		return err
	}
	return mkdirAllPruneSafe(lfs.root, dir)
}

// containsDir reports whether info is one of dirs.
func containsDir(dirs []fs.FileInfo, info fs.FileInfo) bool {
	for _, dir := range dirs {
		if os.SameFile(dir, info) {
			return true
		}
	}
	return false
}
