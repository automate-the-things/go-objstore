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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/jeremyhahn/go-objstore/internal/filelock"
)

// settingSingleProcess says with "true" that no other process changes the store.
// The store then works on a platform or a file system without file locks.
const settingSingleProcess = "singleProcess"

// lockObjectFile takes the lock on an open lock file. Tests replace it.
var lockObjectFile = filelock.Lock

// holdDir takes the hold on a directory. Tests replace it.
var holdDir = filelock.HoldDir

// openLockFile opens the lock file of an object and creates it when it is missing. Tests
// replace it.
var openLockFile = func(dir *os.Root, name string) (*os.File, error) {
	return dir.OpenFile(name, os.O_RDWR|os.O_CREATE, 0600)
}

// errNoLockFile reports that the lock file of an object cannot be opened. The
// lock itself has not been tried.
var errNoLockFile = errors.New("the lock file of the object cannot be opened")

// errHoldUnknown reports that a directory cannot be asked for its hold, so somebody can
// have it.
var errHoldUnknown = errors.New("it is not known whether a change holds the directory")

// turn is the place of an object in this process that one change at a time has.
type turn struct {
	held  chan struct{} // holds one element while a call has the turn
	base  string        // the file name that the first call has used
	users int           // the calls that have the turn or wait for it

	// recordedIn is the root of the store that has the turn, when that store has a
	// change log. turns guards it.
	recordedIn os.FileInfo
}

// turns has the turn of each object that a call changes now, below the folded name of
// the object. An object has one of its own, so the changes of different objects do not wait
// for each other. Two names have one turn only when the directory takes them for one
// file, and then they have one lock file too.
var turns = struct {
	sync.Mutex
	of map[objectID][]*turn
}{of: make(map[objectID][]*turn)}

// takeTurn waits until no other call of this process changes the object, or until the
// context ends. Without it each waiting call would ask for the lock file. A store of a
// single process has no other lock.
func takeTurn(ctx context.Context, dir *objectDir, base string) (release func(), err error) {
	turns.Lock()
	all := turns.of[dir.id]
	at := slices.IndexFunc(all, func(other *turn) bool { return other.base == base })
	if at < 0 {
		at = slices.IndexFunc(all, func(other *turn) bool { return isOneName(dir.Root, other.base, base) })
	}
	var mine *turn
	if at >= 0 {
		mine = all[at]
	} else {
		mine = &turn{held: make(chan struct{}, 1), base: base}
		turns.of[dir.id] = append(all, mine)
	}
	mine.users++
	turns.Unlock()

	leave := func() {
		turns.Lock()
		defer turns.Unlock()
		if mine.users--; mine.users > 0 {
			return
		}
		others := slices.DeleteFunc(turns.of[dir.id], func(other *turn) bool { return other == mine })
		if turns.of[dir.id] = others; len(others) == 0 {
			delete(turns.of, dir.id)
		}
	}
	select {
	case mine.held <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
	follow := func(root os.FileInfo) {
		turns.Lock()
		defer turns.Unlock()
		mine.recordedIn = root
	}
	follow(dir.recordedIn)
	return func() {
		follow(nil)
		<-mine.held
		leave()
	}, nil
}

// errChangeInRecord reports a change that a change log has made while it records one.
var errChangeInRecord = errors.New("RecordChange must not change an object in the directory of a store with a change log")

// refuseInRecord returns errChangeInRecord when a change log makes this change in
// RecordChange, and a store with a change log changes an object below the same root now.
// The store that calls RecordChange is always such a one. It keeps the turn and the lock
// file of its object until RecordChange returns, so two change logs that each change the
// object of the other would never end.
//
// A call does not say who makes it, so the stack of the goroutine is asked. A change that
// RecordChange has another goroutine make is not seen.
func (l *Local) refuseInRecord(dir *objectDir) error {
	var recording []os.FileInfo
	turns.Lock()
	for _, all := range turns.of {
		for _, other := range all {
			if other.recordedIn != nil {
				recording = append(recording, other.recordedIn)
			}
		}
	}
	turns.Unlock()
	if len(recording) == 0 || !isInRecord() {
		return nil
	}
	name, err := filepath.EvalSymlinks(filepath.Join(l.path, dir.name))
	if err == nil {
		name, err = filepath.Abs(name)
	}
	for err == nil {
		var info os.FileInfo
		if info, err = os.Stat(name); err != nil {
			break
		}
		if slices.ContainsFunc(recording, func(root os.FileInfo) bool { return os.SameFile(root, info) }) {
			return errChangeInRecord
		}
		parent := filepath.Dir(name)
		if parent == name {
			return nil
		}
		name = parent
	}
	return dir.checked(fmt.Errorf("failed to find the stores of the directory: %w", err))
}

// recordChangeName is the name of recordChange on a stack.
var recordChangeName = runtime.FuncForPC(reflect.ValueOf((*Local).recordChange).Pointer()).Name()

// isInRecord reports whether this goroutine runs RecordChange for a store.
func isInRecord() bool {
	callers := make([]uintptr, 64)
	n := runtime.Callers(1, callers)
	for n == len(callers) {
		callers = make([]uintptr, 2*len(callers))
		n = runtime.Callers(1, callers)
	}
	frames := runtime.CallersFrames(callers[:n])
	for {
		frame, more := frames.Next()
		if frame.Function == recordChangeName {
			return true
		}
		if !more {
			return false
		}
	}
}

// isOneName reports whether the directory takes two file names for one. The objects may
// not be there, so it makes a file with the first name in it and looks for that with the
// second. When the disk cannot answer, the names count as one.
func isOneName(dir *os.Root, first, second string) bool {
	name, other := probeName(fittingBase(dir, first)), probeName(fittingBase(dir, second))
	for range pruneRetryAttempts {
		file, err := dir.OpenFile(name, os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return true
		}
		one, err := isNamed(dir, file, other)
		// Another process can ask the same and remove the file in between.
		there, terr := isNamed(dir, file, name)
		_ = file.Close()
		_ = dir.Remove(name)
		if one || err != nil || terr != nil {
			return true
		}
		if there {
			return false
		}
	}
	return true
}

// lockChange holds an object for a change: the turn of the object in this process and
// then its lock file, which every process that changes the object takes. The call keeps
// both until the change is in the change log. So one writer at a time uses the waiting
// names of the object, settles what an earlier one left and replaces its two files, and
// the change log has the changes in the order in which they were made. The process that
// ends gives the lock back. objectLocks has the order of all locks.
//
// When the context ends during a wait, its error is returned and nothing is held. It can
// also end right after the wait, so the caller asks it again before it commits.
func (l *Local) lockChange(ctx context.Context, dir *objectDir, key string) (release func(), err error) {
	return l.lockObject(ctx, dir, key, holdObject)
}

// lockDelete is lockChange for the removal of a body. A full disk must not stop that,
// so when the disk has no room for the lock file, it holds the directory of the object
// in place of the file. See holdWithoutRoom.
func (l *Local) lockDelete(ctx context.Context, dir *objectDir, key string) (release func(), err error) {
	return l.lockObject(ctx, dir, key, holdWithoutRoom)
}

// lockObject takes the turn of the object and then, with hold, the lock that the other
// processes see. It refuses a change that a change log must not make.
func (l *Local) lockObject(ctx context.Context, dir *objectDir, key string,
	hold func(ctx context.Context, dir *objectDir, name string) (func(), error),
) (release func(), err error) {
	if err := l.refuseInRecord(dir); err != nil {
		return nil, err
	}
	if l.changeLog != nil {
		if dir.recordedIn, err = dir.store.Stat("."); err != nil {
			return nil, err
		}
	}
	base := filepath.Base(rootName(key))
	leave, err := takeTurn(ctx, dir, base)
	if err != nil {
		return nil, err
	}
	if l.singleProcess {
		return leave, nil
	}
	unlock, err := hold(ctx, dir, lockName(fittingBase(dir.Root, base)))
	if err != nil {
		leave()
		if ended := ctx.Err(); ended != nil {
			return nil, ended
		}
		return nil, dir.checked(err)
	}
	return func() {
		unlock()
		leave()
	}, nil
}

// holdObject takes the lock file of an object, and then waits until no other process
// holds the directory. The order matters: holdWithoutRoom takes the directory first and
// looks for the lock file then. So of two calls for one object at least one sees the
// other. The directory is only looked at and not held, so another
// object in it can be changed at the same time.
func holdObject(ctx context.Context, dir *objectDir, name string) (release func(), err error) {
	release, err = holdLockFile(ctx, dir.Root, name)
	if err != nil {
		return nil, err
	}
	if err := waitForDirectory(ctx, dir); err != nil {
		release()
		return nil, fmt.Errorf("failed to lock the object: %w", err)
	}
	return release, nil
}

// holdWithoutRoom is holdObject for a disk that can have no room for the lock file. Then
// it holds the directory, which needs no room. Nobody has the lock of the object when
// there is no lock file, and a process that finds room and makes one waits in holdObject
// until the directory is free. When there is a lock file, somebody can have its lock, so
// the call lets the directory go and takes the file, which needs no room either.
//
// The directory stays while it is held, also when it is empty: removeEmptyDir leaves it.
func holdWithoutRoom(ctx context.Context, dir *objectDir, name string) (release func(), err error) {
	for attempt := 1; ; attempt++ {
		release, err = holdObject(ctx, dir, name)
		if !errors.Is(err, errNoLockFile) || !isDiskFull(err) {
			return release, err
		}
		leave, holdErr := holdDirectory(ctx, dir)
		if holdErr != nil {
			return nil, errors.Join(err, holdErr)
		}
		_, statErr := dir.Lstat(name)
		if errors.Is(statErr, fs.ErrNotExist) {
			// Before this call had the directory, another one can have removed it.
			if err := dir.checked(nil); err != nil {
				leave()
				return nil, err
			}
			return leave, nil
		}
		leave()
		if statErr != nil || attempt == pruneRetryAttempts {
			return nil, errors.Join(err, statErr)
		}
	}
}

// heldDirectory is a directory that this process holds.
type heldDirectory struct {
	release func()
	users   int
}

// heldDirectories has the directories that this process holds. The deletes of different
// objects share a hold, and no call waits for the hold of its own process: the calls for
// one object take turns, and those for different objects do not wait for each other.
var heldDirectories = struct {
	sync.Mutex
	of map[directoryID]*heldDirectory
}{of: make(map[directoryID]*heldDirectory)}

// holdDirectory holds the directory of an object against the other processes. It waits
// until the context ends.
func holdDirectory(ctx context.Context, dir *objectDir) (release func(), err error) {
	id := dir.id.dir
	var mine *heldDirectory
	err = filelock.Wait(ctx, func() error {
		heldDirectories.Lock()
		defer heldDirectories.Unlock()
		mine = heldDirectories.of[id]
		if mine == nil {
			release, err := holdDir(dir.Root, ".")
			if err != nil {
				return err
			}
			mine = &heldDirectory{release: release}
			heldDirectories.of[id] = mine
		}
		mine.users++
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to hold the directory of the object: %w", err)
	}
	return func() {
		heldDirectories.Lock()
		defer heldDirectories.Unlock()
		if mine.users--; mine.users == 0 {
			delete(heldDirectories.of, id)
			mine.release()
		}
	}, nil
}

// waitForDirectory waits until no other process holds the directory of an object, or
// until the context ends.
func waitForDirectory(ctx context.Context, dir *objectDir) error {
	err := filelock.Wait(ctx, func() error {
		heldDirectories.Lock()
		_, own := heldDirectories.of[dir.id.dir]
		heldDirectories.Unlock()
		if own {
			return nil
		}
		return filelock.CheckDir(dir.Root, ".")
	})
	if errors.Is(err, errors.ErrUnsupported) {
		return nil // so nobody can hold it
	}
	return err
}

// removeEmptyDir removes a directory below root when it is empty and nobody holds it. The
// error is filelock.ErrLocked when somebody does: a delete that is not in the change log
// yet, and a put in a new directory would not wait for it. When the hold cannot be
// taken for another reason, the directory stays too, and the error is errHoldUnknown.
// Only where directories have no hold at all, nobody can have it.
func removeEmptyDir(root *os.Root, name string) error {
	release, err := holdDir(root, name)
	switch {
	case err == nil:
		defer release()
	case errors.Is(err, errors.ErrUnsupported):
	case errors.Is(err, filelock.ErrLocked), errors.Is(err, fs.ErrNotExist):
		return err
	default:
		return fmt.Errorf("%w: %w", errHoldUnknown, err)
	}
	return root.Remove(name)
}

// lockName returns the name of the lock file of an object. It is beside the object,
// so every path that leads to the object leads to it. ValidateKey refuses it as a
// key, and a listing leaves it out. base is the name that fittingBase returns.
func lockName(base string) string {
	return tmpFilePrefix + base + ".lock"
}

// probeName returns the name of the file that isOneName makes for a file name. It is as
// long as the name of the lock file, and a key cannot have it either.
func probeName(base string) string {
	return tmpFilePrefix + base + ".name"
}

// digestBaseLength is the length of a name that digestBase returns.
const digestBaseLength = len("sha256-") + 2*sha256.Size

// digestBase returns a short name for all spellings of a file name that a file system
// can take for one.
func digestBase(base string) string {
	sum := sha256.Sum256([]byte(foldedName(base)))
	return "sha256-" + hex.EncodeToString(sum[:])
}

// fittingBase returns the name that lockName and probeName use for an object. That is
// the file name of the object, or its digest when the directory takes no name as long as
// that of the lock file. An object that another program has put there can have such a
// name. The file system gives the same answer to every process.
//
// The digest is the same for two names that differ only in the letter case, so changes
// of two such objects wait for each other. The folded name is tried too, because the
// spellings of one name can differ in length, and all of them need the same lock.
func fittingBase(dir *os.Root, base string) string {
	for _, spelling := range []string{base, foldedName(base)} {
		if len(spelling) <= digestBaseLength {
			continue // the digest is not shorter
		}
		if _, err := dir.Lstat(lockName(spelling)); err != nil && isNameTooLong(err) {
			return digestBase(base)
		}
	}
	return base
}

// isLockName reports whether a file name is the one of a lock file, or of a file that
// isOneName makes.
func isLockName(name string) bool {
	return strings.HasPrefix(name, tmpFilePrefix) && (strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, ".name"))
}

// removeUnusedLock removes a lock file that its holder has left. It takes the lock
// first and removes the file while it has the lock, as a holder does. So a call that
// waits for the lock finds that the file is gone and starts again. A lock file that a
// change holds stays, and that is no error.
func removeUnusedLock(root *os.Root, name string) error {
	file, err := root.OpenFile(name, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to remove an unused lock file: %w", err)
	}
	defer func() { _ = file.Close() }() // gives the lock back
	err = filelock.Lock(file, false)
	if errors.Is(err, filelock.ErrLocked) {
		return nil
	}
	current := false
	if err == nil {
		current, err = isNamed(root, file, name)
	}
	if err == nil && current {
		err = root.Remove(name)
	}
	if err != nil {
		return fmt.Errorf("failed to remove the unused lock file %q: %w", name, err)
	}
	return nil
}

// waitForLock takes the lock on an open lock file and waits for it until the context ends.
func waitForLock(ctx context.Context, file *os.File) error {
	if ctx.Done() == nil {
		return lockObjectFile(file, true)
	}
	return filelock.Wait(ctx, func() error { return lockObjectFile(file, false) })
}

// holdLockFile creates the lock file when it is missing and waits for its lock until the
// context ends. The holder removes the file, so a call that waited for a removed one
// starts again.
func holdLockFile(ctx context.Context, dir *os.Root, name string) (release func(), err error) {
	for {
		file, err := openLockFile(dir, name)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errNoLockFile, err)
		}
		if err := waitForLock(ctx, file); err != nil {
			_ = file.Close()
			if errors.Is(err, errors.ErrUnsupported) {
				err = fmt.Errorf("%w; set %s to true when one process uses the store", err, settingSingleProcess)
			}
			return nil, fmt.Errorf("failed to lock the object: %w", err)
		}
		current, err := isNamed(dir, file, name)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("failed to lock the object: %w", err)
		}
		if current {
			return func() {
				_ = dir.Remove(name)
				_ = file.Close() // gives the lock back
			}, nil
		}
		_ = file.Close()
	}
}

// isNamed reports whether name still leads to the open file.
func isNamed(dir *os.Root, file *os.File, name string) (bool, error) {
	opened, err := file.Stat()
	if err != nil {
		return false, err
	}
	named, err := dir.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(opened, named), nil
}
