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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// storeLockRetry is the time between two attempts to take the store lock.
const storeLockRetry = 2 * time.Millisecond

// storeLockWait bounds the wait for the store lock. Tests shorten it.
var storeLockWait = 10 * time.Second

// lockStoreFile takes the store lock. Tests replace it to act as a platform
// without the lock.
var lockStoreFile = (*Local).lockStore

// lockStore takes the advisory lock that every process sharing the store's
// directory uses: shared to publish an object, exclusive to judge an object's
// age and delete it. The caller holds the key's lock already when it needs
// both, and calls release when it is done.
//
// Each call opens the lock file anew, so the lock belongs to that call: two
// holders in one Local do not release one another, and two Locals on one
// directory exclude each other as two processes do. The lock ends with the
// process that holds it.
//
// The wait ends with ctx, or after storeLockWait with an error that wraps
// common.ErrUnavailable. Where the platform has no such lock the error wraps
// common.ErrNotSupported.
func (l *Local) lockStore(ctx context.Context, exclusive bool) (release func(), err error) {
	root, err := l.fsRoot()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(storeLockWait)
	for {
		file, err := root.OpenFile(common.StoreLockName, os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return nil, fmt.Errorf("opening the store lock: %w", err)
		}
		if err := waitFileLock(ctx, file, exclusive, deadline); err != nil {
			_ = file.Close()
			return nil, err
		}
		named, err := isNamedFile(root, common.StoreLockName, file)
		if err == nil && named {
			// Closing the file releases the lock.
			return func() { _ = file.Close() }, nil
		}
		_ = file.Close()
		if err != nil {
			return nil, fmt.Errorf("checking the store lock: %w", err)
		}
		// The file was removed while this call waited for it, so its lock
		// excludes nobody. Lock the one that has the name now.
	}
}

// waitFileLock tries to lock file every storeLockRetry until it succeeds, ctx
// ends or the deadline passes.
func waitFileLock(ctx context.Context, file *os.File, exclusive bool, deadline time.Time) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		locked, err := tryLockFile(file, exclusive)
		if err != nil {
			return fmt.Errorf("locking the store: %w", err)
		}
		if locked {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%w: the store lock is held by another operation", common.ErrUnavailable)
		}
		select {
		case <-ctx.Done():
		case <-time.After(storeLockRetry):
		}
	}
}

// isNamedFile reports whether the open file is the one name refers to now.
func isNamedFile(root *os.Root, name string, file *os.File) (bool, error) {
	held, err := file.Stat()
	if err != nil {
		return false, err
	}
	named, err := root.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(held, named), nil
}

// lockStoreToPublish takes the store lock shared, for a writer about to
// rename staged files into place. Where the platform has no lock, writers
// publish without it: nothing is expired there.
func (l *Local) lockStoreToPublish(ctx context.Context) (release func(), err error) {
	release, err = lockStoreFile(l, ctx, false)
	if errors.Is(err, common.ErrNotSupported) {
		return func() {}, nil
	}
	return release, err
}

// removeStoreLock removes the lock file of the store in dir, a directory
// below root, so the directory can be removed. It does so with the exclusive
// lock held and does not wait for it: a lock someone holds means the store is
// in use, and the error wraps common.ErrUnavailable. A store that waited for
// the removed file notices, and locks the file that has the name by then.
func removeStoreLock(root *os.Root, dir string) error {
	name := filepath.Join(dir, common.StoreLockName)
	file, err := root.OpenFile(name, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	locked, err := tryLockFile(file, true)
	if errors.Is(err, common.ErrNotSupported) {
		// Nobody can hold a lock here. The file is closed first because
		// such a platform may refuse to remove an open one.
		_ = file.Close()
		return root.Remove(name)
	}
	if err != nil {
		return err
	}
	if locked {
		// Another call may have removed this file meanwhile; the one that
		// has the name now is then not the one locked here.
		if locked, err = isNamedFile(root, name, file); err != nil {
			return err
		}
	}
	if !locked {
		return fmt.Errorf("%w: the store in %q is in use", common.ErrUnavailable, dir)
	}
	return root.Remove(name)
}
