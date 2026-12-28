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

package replication

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// pathLock is the lock on one log path inside this process.
type pathLock struct {
	mutex sync.Mutex
	users int // holder and waiters, guarded by changeLogLocksMutex
}

// changeLogLocks holds the lock of each log path that somebody holds or waits
// for. The last one to leave removes the entry, so the map does not grow with
// the number of logs that the process has ever used.
var (
	changeLogLocksMutex sync.Mutex
	changeLogLocks      = map[string]*pathLock{}
)

// lockInProcess waits until nobody else in this process holds the lock for key
// and keeps the others out until unlock is called.
func lockInProcess(key string) (unlock func()) {
	changeLogLocksMutex.Lock()
	lock, ok := changeLogLocks[key]
	if !ok {
		lock = &pathLock{}
		changeLogLocks[key] = lock
	}
	lock.users++ // counted before the wait, so the entry stays for the waiter
	changeLogLocksMutex.Unlock()

	lock.mutex.Lock()
	return func() {
		changeLogLocksMutex.Lock()
		defer changeLogLocksMutex.Unlock()
		lock.mutex.Unlock()
		lock.users--
		if lock.users == 0 {
			delete(changeLogLocks, key)
		}
	}
}

// lockLogFile takes the lock on the open lock file. Tests replace it.
var lockLogFile = lockFile

// lockChangeLog waits until no other writer uses the log at path and keeps them
// out until unlock is called. The file lock is on a file of its own, because a
// rewrite and a rotation replace the log file. The lock file is never removed:
// a writer that waits for it would then hold a lock that nobody else sees.
// Without the file lock another process could undo what this one stores, so a
// lock that cannot be taken is an error. With singleProcess the caller has said
// that there is no other process, and the lock inside this one is enough.
func lockChangeLog(path string, singleProcess bool) (unlock func(), err error) {
	key, err := absolutePath(path)
	if err != nil {
		return nil, err
	}
	unlockInProcess := lockInProcess(key)

	file, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- path from configuration
	if err != nil {
		unlockInProcess()
		return nil, err
	}
	// Closing the file releases the lock on it.
	unlock = func() {
		_ = file.Close()
		unlockInProcess()
	}

	err = lockLogFile(file)
	if err == nil || singleProcess {
		return unlock, nil
	}
	unlock()
	if errors.Is(err, errors.ErrUnsupported) {
		return nil, fmt.Errorf("%s: there are no file locks here, and the log is not opened for a single process: %w", file.Name(), err)
	}
	return nil, fmt.Errorf("%s: %w", file.Name(), err)
}

// absolutePath returns one absolute name for all spellings of the path of a log.
// A symbolic link in the directory is followed before the path is cleaned,
// because link/../log is not beside the link but beside the directory it names.
// A directory that cannot be followed is an error: missing/../log names no file,
// and cleaning it would name one in another directory.
func absolutePath(path string) (string, error) {
	dir, name := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.Join(resolved, name))
}
