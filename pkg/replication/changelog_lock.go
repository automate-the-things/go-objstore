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
	"time"

	"github.com/jeremyhahn/go-objstore/internal/filelock"
)

// pathLock is the lock on one log path inside this process.
type pathLock struct {
	held  chan struct{} // holds one element while somebody has the lock
	users int           // holder and waiters, guarded by changeLogLocksMutex
}

// newPathLock returns a lock that nobody holds.
func newPathLock() pathLock {
	return pathLock{held: make(chan struct{}, 1)}
}

// acquire waits for the lock until the context ends. The caller has counted itself as a
// user before, so that the entry of the lock stays while it waits. leave gives that up:
// it runs in unlock, and here when the wait ends without the lock.
func (l *pathLock) acquire(ctx context.Context, remove func()) (unlock func(), err error) {
	leave := func() {
		l.users--
		if l.users == 0 {
			remove()
		}
	}
	select {
	case l.held <- struct{}{}:
	case <-ctx.Done():
		changeLogLocksMutex.Lock()
		defer changeLogLocksMutex.Unlock()
		leave()
		return nil, ctx.Err()
	}
	return func() {
		changeLogLocksMutex.Lock()
		defer changeLogLocksMutex.Unlock()
		<-l.held
		leave()
	}, nil
}

// contextMutex is a mutex whose wait can end with a context. A goroutine that has it can
// itself wait for another process, so a sync must be able to give up here too. The zero
// value is an unlocked mutex.
type contextMutex struct {
	once sync.Once
	held chan struct{} // holds one element while somebody has the mutex
}

func (m *contextMutex) holder() chan struct{} {
	m.once.Do(func() { m.held = make(chan struct{}, 1) })
	return m.held
}

// Lock waits for the mutex, however long that takes.
func (m *contextMutex) Lock() {
	m.holder() <- struct{}{}
}

// lockUntilDone is Lock until the context ends. It then returns the error of the context,
// also when the mutex is free, and the mutex is not locked.
func (m *contextMutex) lockUntilDone(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.holder() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Unlock releases the mutex for the next one that waits.
func (m *contextMutex) Unlock() {
	<-m.holder()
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
// and keeps the others out until unlock is called. When the context ends first, its
// error is returned.
func lockInProcess(ctx context.Context, key string) (unlock func(), err error) {
	changeLogLocksMutex.Lock()
	lock, ok := changeLogLocks[key]
	if !ok {
		created := newPathLock()
		lock = &created
		changeLogLocks[key] = lock
	}
	lock.users++ // counted before the wait, so the entry stays for the waiter
	changeLogLocksMutex.Unlock()

	return lock.acquire(ctx, func() { delete(changeLogLocks, key) })
}

// lockFileInProcess is lockInProcess for a lock file, whatever its path is. The
// caller keeps the file open until unlock, so that no other file gets its
// identity.
func lockFileInProcess(ctx context.Context, file *os.File) (unlock func(), err error) {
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
		lock = &openLockFile{pathLock: newPathLock(), info: info}
		changeLogLockFiles = append(changeLogLockFiles, lock)
	}
	lock.users++
	changeLogLocksMutex.Unlock()

	return lock.acquire(ctx, func() { changeLogLockFiles = slices.DeleteFunc(changeLogLockFiles, sameFile) })
}

// errFileLocked is the error of lockFile when it does not wait and another open file has
// the lock.
var errFileLocked = filelock.ErrLocked

// lockFile takes the exclusive lock on the file. Without wait it returns
// errFileLocked when another open file has the lock.
func lockFile(file *os.File, wait bool) error {
	return filelock.Lock(file, wait)
}

// lockLogFile takes the lock on the open lock file. Tests replace it.
var lockLogFile = lockFile

// The pause between two attempts to take the lock on a file grows from the first of
// these to the second.
const (
	minLockPause = time.Millisecond
	maxLockPause = 50 * time.Millisecond
)

// lockFileUntilDone takes the lock on the open lock file, against other processes. The
// system cannot end a wait for a file lock with a context. So when the context can end,
// lockFileUntilDone asks for the lock again and again, and returns the error of the
// context when that ends first.
func lockFileUntilDone(ctx context.Context, file *os.File) error {
	if ctx.Done() == nil {
		return lockLogFile(file, true)
	}
	for pause := minLockPause; ; pause = min(2*pause, maxLockPause) {
		if err := lockLogFile(file, false); !errors.Is(err, errFileLocked) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// lockChangeLog waits until no other writer uses the log at path and keeps them
// out until unlock is called. The file lock is on a file of its own, because a
// rewrite and a rotation replace the log file. The lock file is never removed:
// a writer that waits for it would then hold a lock that nobody else sees.
// Without the file lock another process could undo what this one stores, so a
// lock that cannot be taken is an error. With singleProcess the caller has said
// that there is no other process, and the lock inside this one is enough. When the
// context ends during the wait, its error is returned.
func lockChangeLog(ctx context.Context, path string, singleProcess bool) (unlock func(), err error) {
	return lockPath(ctx, path, path+".lock", singleProcess)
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
// returned, and nothing waits for the lock any more.
func lockDelivery(ctx context.Context, path, policyID string, singleProcess bool) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lockFile := deliveryLockPath(path, policyID)
	return lockPath(ctx, lockFile, lockFile, singleProcess)
}

// lockPath takes the lock for path, first inside this process and then against other
// processes, on the file lockFile. It makes that file when it is missing. When the context
// ends during a wait, its error is returned.
func lockPath(ctx context.Context, path, lockFile string, singleProcess bool) (unlock func(), err error) {
	key, err := absolutePath(path)
	if err != nil {
		return nil, err
	}
	unlockInProcess, err := lockInProcess(ctx, key)
	if err != nil {
		return nil, err
	}

	file, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- path from configuration
	if err != nil {
		unlockInProcess()
		return nil, err
	}
	unlockFile, err := lockFileInProcess(ctx, file)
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

	err = lockFileUntilDone(ctx, file)
	ended := err != nil && ctx.Err() != nil
	if err == nil || (singleProcess && !ended) {
		return unlock, nil
	}
	unlock()
	if ended {
		return nil, ctx.Err()
	}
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
