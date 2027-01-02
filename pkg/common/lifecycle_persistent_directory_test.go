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

package common

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
)

// noListingFS answers err when its directory is opened, and opens every file.
type noListingFS struct {
	*mockFileSystem
	err error
}

func (n noListingFS) OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
	if name == "." {
		return nil, n.err
	}
	return n.mockFileSystem.OpenFile(name, flag, perm)
}

// TestNewPersistentLifecycleManager_UnreadableDirectory: a directory that cannot
// be opened may hold a policy file in another letter case, so there is no
// manager then, and no empty set of policies.
func TestNewPersistentLifecycleManager_UnreadableDirectory(t *testing.T) {
	for name, cause := range map[string]error{
		"permission": &os.PathError{Op: "openat", Path: ".", Err: syscall.EACCES},
		"I/O":        &os.PathError{Op: "openat", Path: ".", Err: syscall.EIO},
		"unknown":    errors.New("no answer from the server"),
	} {
		t.Run(name, func(t *testing.T) {
			fs := noListingFS{mockFileSystem: newMockFileSystem(), err: cause}
			fs.setData(".Lifecycle-Policies.json", []byte(`{"policies":[]}`))
			if _, err := NewPersistentLifecycleManager(fs, ""); !errors.Is(err, cause) {
				t.Errorf("NewPersistentLifecycleManager() = %v, want %v", err, cause)
			}
			// Any other name is opened as it was configured.
			if _, err := NewPersistentLifecycleManager(fs, "rules"); err != nil {
				t.Errorf("NewPersistentLifecycleManager() of another file = %v", err)
			}
		})
	}
}

// TestNewPersistentLifecycleManager_NoDirectories: a file system that has no
// directories holds the policies all the same.
func TestNewPersistentLifecycleManager_NoDirectories(t *testing.T) {
	for name, cause := range map[string]error{
		"no such name":  &os.PathError{Op: "open", Path: ".", Err: syscall.ENOENT},
		"no such key":   fmt.Errorf("open: %w", ErrKeyNotFound),
		"refused key":   &ValidationError{Field: fieldKey, Message: "not a key"},
		"refused name":  fmt.Errorf("open: %w", ErrInvalidArgument),
		"invalid name":  os.ErrInvalid,
		"not supported": fmt.Errorf("open: %w", ErrNotSupported),
		"unsupported":   errors.ErrUnsupported,
	} {
		t.Run(name, func(t *testing.T) {
			fs := noListingFS{mockFileSystem: newMockFileSystem(), err: cause}
			if _, err := NewPersistentLifecycleManager(fs, ""); err != nil {
				t.Errorf("NewPersistentLifecycleManager() = %v, want a manager", err)
			}
		})
	}
}
