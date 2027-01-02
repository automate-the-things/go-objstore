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
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// The locks of a store, in the order every call takes them. A call may skip
// one, but never takes one that stands above a lock it holds:
//
//  0. the hold of the store (holdStore, lockPolicyChange): shared by a server for
//     as long as it has the store open, exclusive for one policy change of a
//     store that does not hold. In one Local, Local.changeMu comes right before
//     it;
//  1. the archive lock (lockArchive): one archive at a time;
//  2. the key's lock (Local.keyMu): the writers of a key in this Local. A key
//     that hasOtherNames excludes the writers of all keys;
//  3. the store lock (lockStore): shared to publish or delete an object,
//     exclusive to judge an object and act on it. Its turn file comes right
//     before it, and is held only by a caller that waits for the lock
//     exclusively;
//  4. the publication lock of the key (lockToPublish): the writers of a key in
//     every process and every Local on the directory. A key that may be a second
//     name for the files of another key takes all of them, in ascending order;
//  5. the policy lock: the mutex of the policy manager and then, for policies in
//     a file, the lock of that file. A pass holds it from the last look at the
//     policy to the end of the removal (whileHeld), so every policy change comes
//     before that look or after the removal. A change holds it for its save;
//  6. Local.pruneMu: creating and pruning directories in this Local.
//
// 0, 1, 3 and 4 are files in the store's root. Who has the store lock exclusively
// needs no publication lock, since every holder of one has the store lock
// shared.

// storeLockRetry is the time between two attempts to take the store lock.
const storeLockRetry = 2 * time.Millisecond

// storeTurnName is the file in the store's root that is locked by the one
// caller whose turn it is to get the store lock exclusively. While it is
// locked no further caller tries to share the store lock.
const storeTurnName = common.TempFilePrefix + "objstore-turn.lock"

// archiveLockName is the file in the store's root that is locked by the one
// archive under way in the store.
const archiveLockName = common.TempFilePrefix + "objstore-archive.lock"

// storeHoldName is the file in the store's root that a server keeps locked,
// shared with other servers, for as long as it has the store open. It is empty,
// and without a lock it means nothing.
const storeHoldName = common.TempFilePrefix + "objstore-hold"

// settingHoldStore is the setting with which a server holds its store.
const settingHoldStore = "holdStore"

// publishLocks is the number of publication lock files. A key uses the one its
// hash selects, so the writers of two keys seldom meet, and then wait for no
// more than the two renames of the other. Every process on a directory must
// use the same number and the same hash.
const publishLocks = 16

// publishLockName returns the name of publication lock file n in the store's
// root.
func publishLockName(n uint32) string {
	return fmt.Sprintf("%sobjstore-publish-%02d.lock", common.TempFilePrefix, n)
}

// publishLockOf returns the name of the publication lock file of an ASCII key.
// Keys that share a lock in keyLocks share it here.
func publishLockOf(key string) string {
	hash := fnv.New32a()
	_, _ = io.WriteString(hash, lockName(key))
	return publishLockName(hash.Sum32() % publishLocks)
}

// storeLockWait bounds the wait for each of the locks in the store's root.
// Tests shorten it.
var storeLockWait = 10 * time.Second

// storeHoldWait bounds the wait of a policy change for the hold file. It is long
// enough for the change of another process, which writes the policy file once, so
// what is still locked then is held by a server. Tests shorten it.
var storeHoldWait = time.Second

// What a wait for a lock answers when it has lasted storeLockWait.
var (
	errStoreLockBusy = fmt.Errorf("%w: the store lock is held by another operation", common.ErrUnavailable)
	errPublishBusy   = fmt.Errorf("%w: the object's publication lock is held by another operation", common.ErrUnavailable)
	errArchiveBusy   = fmt.Errorf("%w: another archive of the store is under way", common.ErrUnavailable)
	errHoldBusy      = fmt.Errorf("%w: another process keeps changing the lifecycle policies of the store", common.ErrUnavailable)
)

// lockStoreFile takes the store lock, lockArchiveFile the archive lock and
// lockHoldFile the lock of the hold file. Tests replace them to act as a platform
// without the lock.
var (
	lockStoreFile   = (*Local).lockStore
	lockArchiveFile = (*Local).lockArchive
	lockHoldFile    = lockFileBelow
)

// lockStore takes the advisory lock that every process sharing the store's
// directory uses: shared to publish an object, exclusive to judge an object's
// age and delete it. The caller holds the key's lock already when it needs
// both, and calls release when it is done. After storeLockWait the error is
// errStoreLockBusy; see lockRootFile for the rest.
//
// Shared holders whose holds overlap never leave the lock free, so a caller
// that wants it exclusively first locks the turn file, and keeps that until it
// has the store lock. A caller that wants to share the lock waits until the
// turn file is free, once, and does not keep it. So an exclusive caller waits
// only for those that passed the turn file before it, and one that passed takes
// part in every later release of the store lock, whoever has the turn by then.
func (l *Local) lockStore(ctx context.Context, exclusive bool) (release func(), err error) {
	root, err := l.fsRoot()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(storeLockWait)
	if exclusive {
		releaseTurn, err := lockFileBelow(ctx, root, storeTurnName, true, deadline, errStoreLockBusy)
		if err != nil {
			return nil, err
		}
		defer releaseTurn()
	} else if err := awaitStoreTurn(ctx, root, deadline); err != nil {
		return nil, err
	}
	return lockFileBelow(ctx, root, common.StoreLockName, exclusive, deadline, errStoreLockBusy)
}

// awaitStoreTurn waits until no caller holds the turn file below root. It has
// the file locked for no longer than it takes to close it, so that many callers
// at once still leave it free for the next exclusive one. A file that lost its
// name meanwhile needs no second look: the turn only orders the callers, and
// the store lock alone keeps them apart.
func awaitStoreTurn(ctx context.Context, root *os.Root, deadline time.Time) error {
	file, err := root.OpenFile(storeTurnName, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("opening the lock file %s: %w", storeTurnName, err)
	}
	err = waitFileLock(ctx, file, false, deadline, errStoreLockBusy)
	_ = file.Close()
	return err
}

// lockArchive takes the advisory lock that orders the archives of the store's
// directory, in every process sharing it: one copy at a time, held from before
// the object is opened until the destination has returned and the source is
// removed or kept. So a slow copy cannot end after a later one and overwrite
// it. The caller holds neither a key's lock nor the store lock: those are
// taken after this one. Only archives take it, so nothing else waits for a
// copy. After storeLockWait the error is errArchiveBusy; see lockRootFile for
// the rest.
func (l *Local) lockArchive(ctx context.Context) (release func(), err error) {
	return l.lockRootFile(ctx, archiveLockName, true, errArchiveBusy)
}

// lockRootFile locks the file name in the store's root, which it creates when
// it is not there.
//
// Each call opens the lock file anew, so the lock belongs to that call: two
// holders in one Local do not release one another, and two Locals on one
// directory exclude each other as two processes do. The lock ends with the
// process that holds it.
//
// The wait ends with ctx, or after storeLockWait with busy. Where the platform
// has no such lock the error wraps common.ErrNotSupported.
func (l *Local) lockRootFile(ctx context.Context, name string, exclusive bool, busy error) (release func(), err error) {
	root, err := l.fsRoot()
	if err != nil {
		return nil, err
	}
	return lockFileBelow(ctx, root, name, exclusive, time.Now().Add(storeLockWait), busy)
}

// holdStore takes the hold of the store below root for a server: the shared lock
// of the hold file, which lasts until release is called or the process ends.
// While a server has it, lockPolicyChange refuses the policy changes of every
// store that does not hold. Servers on one directory do not exclude each other.
//
// A policy change of another process may have the file locked. After
// storeLockWait the error is errHoldBusy. Where the lock cannot be had at all,
// see lockCannotBeHad, that is logged, and release is nil: the store is open and
// not held.
func (l *Local) holdStore(root *os.Root) (release func(), err error) {
	release, err = lockHoldFile(context.Background(), root, storeHoldName, false, time.Now().Add(storeLockWait), errHoldBusy)
	if err != nil && lockCannotBeHad(err) {
		l.logLifecycle(slog.LevelWarn, "lifecycle: the store is not held, so another process that changes its policies is not refused", err)
		return nil, nil
	}
	return release, err
}

// setHold installs release as the end of the store's hold, nil for none, and
// ends the hold it replaces.
func (l *Local) setHold(release func()) {
	l.holdMu.Lock()
	old := l.releaseHold
	l.releaseHold = release
	l.holdMu.Unlock()
	if old != nil {
		old()
	}
}

// lockPolicyChange is called before a policy of the store is added or removed,
// and release after it. A store that holds (holdStore) takes nothing. Any other
// store takes the hold file exclusively: a server that holds the store then
// waits with its start until the change is written, and a change is refused
// while a server has the store open. The error wraps common.ErrUnavailable.
//
// The changes of one Local wait for each other first, each with a storeHoldWait
// of its own, so many at once are not taken for a server.
//
// Where the platform has no such lock, and in a directory where there is no hold
// file and this process cannot make one, the change goes on without it.
func (l *Local) lockPolicyChange() (release func(), err error) {
	l.holdMu.Lock()
	holds := l.releaseHold != nil
	l.holdMu.Unlock()
	if holds {
		return func() {}, nil
	}
	root, err := l.fsRoot()
	if errors.Is(err, common.ErrPathNotSet) {
		return func() {}, nil // never configured: there is no directory to hold
	}
	if err != nil {
		return nil, err
	}

	l.changeMu.Lock()
	busy := fmt.Errorf("%w: a server holds the store %q: make the policy change through the server", common.ErrUnavailable, l.path)
	unlock, err := lockHoldFile(context.Background(), root, storeHoldName, true, time.Now().Add(storeHoldWait), busy)
	if err == nil {
		return func() {
			unlock()
			l.changeMu.Unlock()
		}, nil
	}
	l.changeMu.Unlock()
	if errors.Is(err, common.ErrNotSupported) {
		return func() {}, nil
	}
	if lockCannotBeHad(err) {
		// Who holds the store has made the file.
		if _, statErr := root.Lstat(storeHoldName); errors.Is(statErr, fs.ErrNotExist) {
			return func() {}, nil
		}
	}
	return nil, err
}

// lockFileBelow is lockRootFile with the root and the end of the wait given.
func lockFileBelow(ctx context.Context, root *os.Root, name string, exclusive bool, deadline time.Time, busy error) (release func(), err error) {
	for {
		file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return nil, fmt.Errorf("opening the lock file %s: %w", name, err)
		}
		if err := waitFileLock(ctx, file, exclusive, deadline, busy); err != nil {
			_ = file.Close()
			return nil, err
		}
		named, err := isNamedFile(root, name, file)
		if err == nil && named {
			// Closing the file releases the lock.
			return func() { _ = file.Close() }, nil
		}
		_ = file.Close()
		if err != nil {
			return nil, fmt.Errorf("checking the lock file %s: %w", name, err)
		}
		// The file was removed while this call waited for it, so its lock
		// excludes nobody. Lock the one that has the name now.
	}
}

// waitFileLock tries to lock file every storeLockRetry until it succeeds, ctx
// ends or the deadline passes, which it answers with busy.
func waitFileLock(ctx context.Context, file *os.File, exclusive bool, deadline time.Time, busy error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		locked, err := tryLockFile(file, exclusive)
		if err != nil {
			return fmt.Errorf("locking %s: %w", file.Name(), err)
		}
		if locked {
			return nil
		}
		if !time.Now().Before(deadline) {
			return busy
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

// lockToPublish takes the store lock shared and then the publication lock of
// key, for a writer about to rename staged files into place or to delete an
// object. An object is two files, so without the second lock two writers of one
// key in different Locals could leave the data of one beside the sidecar of the
// other. The caller holds the key's lock and stages nothing under these.
//
// A key below a symbolic link, or with a byte outside ASCII, takes every
// publication lock, see publishLocksFor.
//
// Where the platform has no lock, writers go on without both: nothing is
// expired there, and only the writers in one Local are ordered.
func (l *Local) lockToPublish(ctx context.Context, key string) (release func(), err error) {
	releaseStore, err := lockStoreFile(l, ctx, false)
	if errors.Is(err, common.ErrNotSupported) {
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	releases := []func(){releaseStore}
	release = func() {
		for _, r := range slices.Backward(releases) {
			r()
		}
	}
	root, err := l.fsRoot()
	if err != nil {
		release()
		return nil, err
	}
	deadline := time.Now().Add(storeLockWait)
	for _, name := range publishLocksFor(root, key) {
		releaseKey, err := lockFileBelow(ctx, root, name, true, deadline, errPublishBusy)
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, releaseKey)
	}
	return release, nil
}

// publishLocksFor returns the names of the publication lock files a writer of
// key takes, in the order it takes them. That is the one lock of the key while
// the key is the only name of the object's files: it is ASCII, and every
// directory above the object is a real one.
//
// A key that hasOtherNames, or that is below a symbolic link or a directory that
// cannot be read, may share the files of another key, whose lock is not known
// here. Such a writer takes every publication lock, so it waits for the writers
// of all names and they for it. The order is the same for all, so no two of them
// can each hold a lock the other waits for.
//
// A directory that the system mounts at a second place in the store looks like
// a real one and is not noticed.
func publishLocksFor(root *os.Root, key string) []string {
	if hasOtherNames(key) {
		return allPublishLocks()
	}
	for dir := filepath.Dir(rootName(key)); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
			continue
		}
		return allPublishLocks()
	}
	return []string{publishLockOf(key)}
}

// allPublishLocks returns the names of the publication lock files in ascending
// order, the one order in which they are taken.
func allPublishLocks() []string {
	all := make([]string, 0, publishLocks)
	for n := range uint32(publishLocks) {
		all = append(all, publishLockName(n))
	}
	return all
}

// removeStoreLock removes the files the store in dir, a directory below root,
// keeps for itself, so the directory can be removed: the archive ID file, the
// publication lock files, the hold, archive lock, turn and store lock files, and
// the lock files of its policy files, whose names in dir are policyLocks. It has
// the exclusive lock of the hold, of the archive, of the turn, of the store and
// of the policy files, taken in that order, and does not wait for them: a lock someone holds means the store
// is in use, none of the files is removed, and the error wraps
// common.ErrUnavailable. A store that waited for a removed file notices, and
// locks the file that has the name by then. The publication locks have no
// holder then, and go before the store lock file does.
//
// A directory that holds anything else, such as a policy file, keeps all of
// them: it cannot be removed, and the store in it goes on archiving under the
// prefix it has.
func removeStoreLock(root *os.Root, dir string, policyLocks []string) error {
	var names []string
	var releases []func()
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	for _, lockName := range append([]string{storeHoldName, archiveLockName, storeTurnName, common.StoreLockName}, policyLocks...) {
		name := filepath.Join(dir, lockName)
		release, err := lockToRemove(root, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if errors.Is(err, common.ErrUnavailable) {
			return fmt.Errorf("%w: the store in %q is in use", common.ErrUnavailable, dir)
		}
		if err != nil {
			return err
		}
		names = append(names, name)
		releases = append(releases, release)
	}
	unlocked := []string{filepath.Join(dir, archiveIDName)}
	for n := range uint32(publishLocks) {
		unlocked = append(unlocked, filepath.Join(dir, publishLockName(n)))
	}
	own, err := holdsOnly(root, dir, append(slices.Clone(names), unlocked...))
	if err != nil || !own {
		return err
	}
	for _, name := range unlocked {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, name := range names {
		if err := root.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

// holdsOnly reports whether every file below dir, at any depth, is one of
// names. All names are relative to root.
func holdsOnly(root *os.Root, dir string, names []string) (bool, error) {
	own := true
	err := fs.WalkDir(root.FS(), filepath.ToSlash(dir), func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.IsDir() && !slices.Contains(names, filepath.FromSlash(path)) {
			own = false
			return fs.SkipAll
		}
		return nil
	})
	return own, err
}

// lockToRemove makes one attempt to lock the file name below root exclusively.
// The error wraps fs.ErrNotExist when there is no such file, and
// common.ErrUnavailable when someone holds its lock.
func lockToRemove(root *os.Root, name string) (release func(), err error) {
	file, err := root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	locked, err := tryLockFile(file, true)
	if errors.Is(err, common.ErrNotSupported) {
		// Nobody can hold a lock here. The file is closed first because
		// such a platform may refuse to remove an open one.
		_ = file.Close()
		return func() {}, nil
	}
	if err == nil && locked {
		// Another call may have removed this file meanwhile; the one that
		// has the name now is then not the one locked here.
		locked, err = isNamedFile(root, name, file)
	}
	if err == nil && !locked {
		err = fmt.Errorf("%w: %q is locked", common.ErrUnavailable, name)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
