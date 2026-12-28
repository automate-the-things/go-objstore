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
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// pathLock is the lock on one log path inside this process.
type pathLock struct {
	mutex sync.Mutex
	users int // holder and waiters, guarded by changeLogLocksMutex
}

// openLockFile is the lock on one lock file inside this process.
type openLockFile struct {
	pathLock
	info os.FileInfo
}

// changeLogLocks holds the lock of each log path that somebody holds or waits
// for. The last one to leave removes the entry, so the map does not grow with
// the number of logs that the process has ever used.
// changeLogLockFiles does the same for each lock file, because two paths can
// name one log: a file system that ignores case takes changes.jsonl and
// CHANGES.jsonl for the same file.
var (
	changeLogLocksMutex sync.Mutex
	changeLogLocks      = map[string]*pathLock{}
	changeLogLockFiles  []*openLockFile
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

// lockFileInProcess is lockInProcess for a lock file, whatever its path is. The
// caller keeps the file open until unlock, so that no other file gets its
// identity.
func lockFileInProcess(file *os.File) (unlock func(), err error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	sameFile := func(lock *openLockFile) bool { return os.SameFile(lock.info, info) }

	changeLogLocksMutex.Lock()
	var lock *openLockFile
	if i := slices.IndexFunc(changeLogLockFiles, sameFile); i >= 0 {
		lock = changeLogLockFiles[i]
	} else {
		lock = &openLockFile{info: info}
		changeLogLockFiles = append(changeLogLockFiles, lock)
	}
	lock.users++
	changeLogLocksMutex.Unlock()

	lock.mutex.Lock()
	return func() {
		changeLogLocksMutex.Lock()
		defer changeLogLocksMutex.Unlock()
		lock.mutex.Unlock()
		lock.users--
		if lock.users == 0 {
			changeLogLockFiles = slices.DeleteFunc(changeLogLockFiles, sameFile)
		}
	}, nil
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
	return lockPath(path, path+".lock", singleProcess)
}

// deliveryLockPath is the lock file for the syncs of one policy, beside the log. The id
// of a policy can have any length and any character, so the name has a part of its hash.
// Two policies with the same part only wait for each other. The suffix is no longer than
// that of a backup, so it asks for no shorter name of the log.
func deliveryLockPath(path, policyID string) string {
	hash := sha256.Sum256([]byte(policyID))
	return fmt.Sprintf("%s.sync%x", path, hash[:3])
}

// lockDelivery waits until no other sync of the policy uses the log and keeps them out
// until unlock is called, also those of other processes. A sync holds it from the look
// at the log to the last acknowledgement. Otherwise it could apply an old delete after
// another sync has applied and acknowledged the later put. Writers use another lock, so
// they go on while objects are copied. When the context ends first, its error is
// returned, and the lock is released as soon as the wait for it ends.
func lockDelivery(ctx context.Context, path, policyID string, singleProcess bool) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type lock struct {
		unlock func()
		err    error
	}
	locked := make(chan lock) // without a buffer, so a lock is handed over or released
	go func() {
		lockFile := deliveryLockPath(path, policyID)
		unlock, err := lockPath(lockFile, lockFile, singleProcess)
		select {
		case locked <- lock{unlock, err}:
		case <-ctx.Done():
			if err == nil {
				unlock()
			}
		}
	}()
	select {
	case lock := <-locked:
		return lock.unlock, lock.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// lockPath takes the lock for path, first inside this process and then against other
// processes, on the file lockFile. It makes that file when it is missing.
func lockPath(path, lockFile string, singleProcess bool) (unlock func(), err error) {
	key, err := absolutePath(path)
	if err != nil {
		return nil, err
	}
	unlockInProcess := lockInProcess(key)

	file, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- path from configuration
	if err != nil {
		unlockInProcess()
		return nil, err
	}
	unlockFile, err := lockFileInProcess(file)
	if err != nil {
		unlockInProcess()
		return nil, errors.Join(err, file.Close())
	}
	// Closing the file releases the lock on it.
	unlock = func() {
		unlockFile()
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
