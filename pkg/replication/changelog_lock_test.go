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
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockHelperEnv holds the path of the log for the helper processes of
// TestOtherProcesses.
const lockHelperEnv = "OBJSTORE_TEST_CHANGELOG"

func openLog(t *testing.T, path string, maxSize int64) *JSONLChangeLog {
	t.Helper()
	cl, err := NewJSONLChangeLog(path, maxSize)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cl.Close() })
	return cl
}

// storedKeys returns the keys in the log and in all its backups.
func storedKeys(t *testing.T, path string) []string {
	t.Helper()
	files, err := filepath.Glob(path + ".[0-9]*")
	require.NoError(t, err)
	var keys []string
	for _, file := range append(files, path) {
		cl := openLog(t, file, 1<<30)
		require.NoError(t, cl.ensureFile())
		events, fragment, err := cl.readLog()
		require.NoError(t, err)
		require.Empty(t, fragment)
		for _, event := range events {
			keys = append(keys, event.Key)
		}
	}
	return keys
}

// Two handles that meet the same cut-off line repair it once, and neither
// removes the change that the other one has stored.
func TestTwoHandlesCutLastLine(t *testing.T) {
	captureLog(t)
	for range 50 {
		first, path := openLogWith(t, lineA+"\n"+cutLine, 1<<20)
		second := openLog(t, path, 1<<20)

		start := make(chan struct{})
		var writers sync.WaitGroup
		for key, cl := range map[string]*JSONLChangeLog{"first": first, "second": second} {
			writers.Go(func() {
				<-start
				assert.NoError(t, cl.RecordChange(ChangeEvent{Key: key, Operation: "put"}))
			})
		}
		close(start)
		writers.Wait()

		require.ElementsMatch(t, []string{"a", "first", "second"}, unprocessedKeys(t, first))
		assertContent(t, path+".partial", cutLine+"\n")
	}
}

// A rewrite through one handle replaces the file. The other handle goes on
// with the new file.
func TestTwoHandlesRewrite(t *testing.T) {
	first, path := openLogWith(t, lineA+"\n", 1<<20)
	second := openLog(t, path, 1<<20)

	require.NoError(t, first.MarkProcessed("a", "p"))
	assert.Empty(t, unprocessedKeys(t, second))
	require.NoError(t, second.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
	assert.Equal(t, []string{"b"}, unprocessedKeys(t, first))
}

// Rotations through two handles in the same second keep every change.
func TestTwoHandlesRotate(t *testing.T) {
	first, path := openLogWith(t, lineA+"\n", 1<<20)
	second := openLog(t, path, 1<<20)

	require.NoError(t, first.Rotate())
	require.NoError(t, second.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
	assert.Equal(t, []string{"b"}, unprocessedKeys(t, first))
	require.NoError(t, second.Rotate())
	require.NoError(t, first.Rotate())
	assert.ElementsMatch(t, []string{"a", "b"}, storedKeys(t, path))
}

// setRename replaces the rename of the change log during the test.
func setRename(t *testing.T, rename func(oldPath, newPath string) error) {
	t.Helper()
	previous := renameLog
	t.Cleanup(func() { renameLog = previous })
	renameLog = rename
}

// windowsRename renames like Windows, which refuses it while either file is
// open. It also refuses it when the log is not locked.
// lockUsers returns how many hold the lock for key or wait for it.
func lockUsers(key string) int {
	changeLogLocksMutex.Lock()
	defer changeLogLocksMutex.Unlock()
	if lock, ok := changeLogLocks[key]; ok {
		return lock.users
	}
	return 0
}

// registeredLocks returns the number of entries for logs in dir and for lock
// files. No other test runs at the same time.
func registeredLocks(t *testing.T, dir string) int {
	t.Helper()
	prefix, err := absolutePath(filepath.Join(dir, "log"))
	require.NoError(t, err)
	changeLogLocksMutex.Lock()
	defer changeLogLocksMutex.Unlock()
	count := len(changeLogLockFiles)
	for key := range changeLogLocks {
		if strings.HasPrefix(key, prefix) {
			count++
		}
	}
	return count
}

// The process keeps no lock for a path that nobody uses, also when the lock
// file cannot be opened. The lock file itself stays.
func TestLockRegistryForgets(t *testing.T) {
	dir := t.TempDir()
	for i := range 5 {
		path := filepath.Join(dir, fmt.Sprintf("log-%d", i))
		cl := openLog(t, path, 1<<20)
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
		assert.FileExists(t, path+".lock")
	}
	assert.Zero(t, registeredLocks(t, dir))

	blocked := filepath.Join(dir, "log-blocked")
	require.NoError(t, os.Mkdir(blocked+".lock", 0o700))
	_, err := lockChangeLog(t.Context(), blocked, false)
	require.Error(t, err)
	assert.Zero(t, registeredLocks(t, dir))
}

// setLockFile replaces the lock on the lock file during the test.
func setLockFile(t *testing.T, lock func(*os.File) error) {
	t.Helper()
	previous := lockLogFile
	t.Cleanup(func() { lockLogFile = previous })
	lockLogFile = func(file *os.File, _ bool) error { return lock(file) }
}

// Where the lock against other processes cannot be taken, a change log is
// refused, unless the caller says that there is no other process.
func TestNoFileLocks(t *testing.T) {
	for name, failure := range map[string]error{
		"no file locks": errors.ErrUnsupported,
		"lock refused":  errors.New("no locks available"),
	} {
		for _, closeIdle := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, closeIdle=%t", name, closeIdle), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "changes.jsonl")
				before, err := newJSONLChangeLog(path, 1<<20, closeIdle)
				require.NoError(t, err)
				t.Cleanup(func() { _ = before.Close() })
				setLockFile(t, func(*os.File) error { return failure })

				_, err = newJSONLChangeLog(path, 1<<20, closeIdle)
				require.ErrorIs(t, err, failure)
				require.ErrorIs(t, before.RecordChange(ChangeEvent{Key: "a", Operation: "put"}), failure)
				_, err = before.GetUnprocessed("p")
				require.ErrorIs(t, err, failure)
				assertContent(t, path, "")

				single, err := openJSONLChangeLog(path, 1<<20, closeIdle, true)
				require.NoError(t, err)
				t.Cleanup(func() { _ = single.Close() })
				require.NoError(t, single.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
				require.NoError(t, single.MarkProcessed("a", "p"))
				assert.Empty(t, unprocessedKeys(t, single))
				assert.Zero(t, registeredLocks(t, filepath.Dir(path)))
			})
		}
	}
}

// Change logs for a single process still take turns inside it.
func TestSingleProcessHandles(t *testing.T) {
	setLockFile(t, func(*os.File) error { return errors.ErrUnsupported })
	path := filepath.Join(t.TempDir(), "changes.jsonl")
	names := []string{"one", "two", "three"}
	var writers sync.WaitGroup
	for _, name := range names {
		cl, err := NewSingleProcessJSONLChangeLog(path, 1<<20)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cl.Close() })
		writers.Go(func() { assert.NoError(t, writeAll(cl, name)) })
	}
	writers.Wait()
	setLockFile(t, func(file *os.File) error { return lockFile(file, true) })
	assert.ElementsMatch(t, keysOfWriters(names...), storedKeys(t, path))
}

// Two paths that name one lock file share the lock inside the process, also
// where the file lock cannot be taken. The hard link stands in for a file system
// that ignores case. A log beside them has a lock of its own.
func TestSingleProcessPathAlias(t *testing.T) {
	setLockFile(t, func(*os.File) error { return errors.ErrUnsupported })
	dir := t.TempDir()
	path, alias := filepath.Join(dir, "changes.jsonl"), filepath.Join(dir, "CHANGES.jsonl")
	require.NoError(t, os.WriteFile(path+".lock", nil, 0o600))
	if err := os.Link(path+".lock", alias+".lock"); err != nil {
		t.Skipf("needs hard links: %v", err)
	}

	unlock, err := lockChangeLog(t.Context(), path, true)
	require.NoError(t, err)
	unlockOther, err := lockChangeLog(t.Context(), filepath.Join(dir, "other.jsonl"), true)
	require.NoError(t, err)
	unlockOther()

	second := make(chan func())
	go func() {
		unlock, err := lockChangeLog(t.Context(), alias, true)
		assert.NoError(t, err)
		second <- unlock
	}()
	select {
	case unlockSecond := <-second:
		t.Error("two holders at the same time")
		unlockSecond()
		unlock()
	case <-time.After(200 * time.Millisecond):
		unlock()
		(<-second)()
	}
	assert.Zero(t, registeredLocks(t, dir))
}

// waitForLockUsers waits until the entry of the key counts so many holders and
// waiters, and ends the test when it never does.
func waitForLockUsers(t *testing.T, key string, users int) {
	t.Helper()
	require.Eventually(t, func() bool { return lockUsers(key) == users }, 10*time.Second, time.Millisecond)
}

// holdInProcess takes the lock for key and returns the function that releases it.
func holdInProcess(t *testing.T, key string) (unlock func()) {
	t.Helper()
	unlock, err := lockInProcess(t.Context(), key)
	assert.NoError(t, err)
	return unlock
}

// A sync that gives up its wait for the lock of its policy leaves nothing behind, however
// often it is tried while the owner keeps the lock: no entry in the registry counts it,
// and no goroutine waits. The owner can be in this process, have another path that names
// the same lock file, or be another process, for which a second open file stands in.
func TestLockDeliveryTimeouts(t *testing.T) {
	const attempts = 20
	inProcess := func(t *testing.T, path string) func() {
		unlock, err := lockDelivery(t.Context(), path, "p", false)
		require.NoError(t, err)
		return unlock
	}
	for name, hold := range map[string]func(t *testing.T, path string) func(){
		"same path": inProcess,
		"other path": func(t *testing.T, path string) func() {
			alias := filepath.Join(filepath.Dir(path), "alias")
			lockFile := deliveryLockPath(path, "p")
			require.NoError(t, os.WriteFile(lockFile, nil, 0o600))
			if err := os.Link(lockFile, deliveryLockPath(alias, "p")); err != nil {
				t.Skipf("needs hard links: %v", err)
			}
			return inProcess(t, alias)
		},
		"other process": func(t *testing.T, path string) func() {
			file, err := os.Create(deliveryLockPath(path, "p"))
			require.NoError(t, err)
			if err := lockLogFile(file, true); err != nil {
				_ = file.Close()
				t.Skipf("no file locks: %v", err)
			}
			return func() { assert.NoError(t, file.Close()) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "log")
			release := hold(t, path)
			key, err := absolutePath(deliveryLockPath(path, "p"))
			require.NoError(t, err)
			entries, users, goroutines := registeredLocks(t, dir), lockUsers(key), runtime.NumGoroutine()

			for range attempts {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
				_, err := lockDelivery(ctx, path, "p", false)
				cancel()
				require.ErrorIs(t, err, context.DeadlineExceeded)
			}
			assert.Equal(t, entries, registeredLocks(t, dir))
			assert.Equal(t, users, lockUsers(key))
			assert.Less(t, runtime.NumGoroutine(), goroutines+attempts)

			acquired := make(chan error, 1)
			go func() {
				unlock, err := lockDelivery(t.Context(), path, "p", false)
				if err == nil {
					unlock()
				}
				acquired <- err
			}()
			select {
			case err := <-acquired:
				t.Errorf("a second holder while the owner has the lock: %v", err)
				release()
			case <-time.After(100 * time.Millisecond):
				release()
				require.NoError(t, <-acquired)
			}
			assert.Zero(t, registeredLocks(t, dir))
		})
	}
}

// With a log for a single process, the end of the context is an error too: it does not
// count as a file lock that cannot be taken.
func TestLockDeliveryTimeoutSingleProcess(t *testing.T) {
	dir := t.TempDir()
	setLockFile(t, func(*os.File) error { return errFileLocked })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := lockDelivery(ctx, filepath.Join(dir, "log"), "p", true)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Zero(t, registeredLocks(t, dir))
}

// A waiter keeps the entry when the holder leaves, so somebody who comes later
// still waits for it.
func TestLockRegistryKeepsWaiter(t *testing.T) {
	key := filepath.Join(t.TempDir(), "log")
	unlockFirst := holdInProcess(t, key)
	second := make(chan func(), 1)
	go func() { second <- holdInProcess(t, key) }()
	waitForLockUsers(t, key, 2)
	unlockFirst()
	unlockSecond := <-second
	if users := lockUsers(key); users != 1 {
		unlockSecond()
		t.Fatalf("the entry of the holder counts %d users", users)
	}

	third := make(chan func(), 1)
	go func() { third <- holdInProcess(t, key) }()
	waitForLockUsers(t, key, 2)
	select {
	case unlockThird := <-third:
		unlockThird()
		unlockSecond()
		t.Fatal("two holders at the same time")
	case <-time.After(200 * time.Millisecond):
	}
	unlockSecond()
	(<-third)()
	assert.Zero(t, lockUsers(key))
}

// Holders of one path exclude each other while its entry is removed and made
// again. The race detector sees the counter when they do not. The file lock is
// left out, because it would hide a fault here.
func TestLockRegistryExcludes(t *testing.T) {
	const holders, rounds = 4, 2000
	key := filepath.Join(t.TempDir(), "log")
	counter, removed := 0, 0
	var group sync.WaitGroup
	for range holders {
		group.Go(func() {
			for range rounds {
				unlock := holdInProcess(t, key)
				counter++
				if lockUsers(key) == 1 {
					removed++ // nobody waits, so unlock may remove the entry
				}
				unlock()
			}
		})
	}
	group.Wait()
	assert.Equal(t, holders*rounds, counter)
	assert.Positive(t, removed)
	assert.Zero(t, lockUsers(key))
}

func windowsRename(logPath string) func(oldPath, newPath string) error {
	return func(oldPath, newPath string) error {
		descriptors, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return err
		}
		for _, descriptor := range descriptors {
			target, err := os.Readlink("/proc/self/fd/" + descriptor.Name())
			if err == nil && (target == oldPath || target == newPath) {
				return fmt.Errorf("%s is open", target)
			}
		}
		key, err := absolutePath(logPath)
		if err != nil {
			return err
		}
		if lockUsers(key) == 0 {
			return fmt.Errorf("%s is not locked", logPath)
		}
		return os.Rename(oldPath, newPath)
	}
}

// Where an open file cannot be renamed or replaced, no change log keeps the
// file open while another one, or itself, renames it.
func TestRenameWithoutOpenFile(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("needs /proc/self/fd")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(dir, "changes.jsonl")
	setRename(t, windowsRename(path))
	open := func(maxSize int64) *JSONLChangeLog {
		cl, err := newJSONLChangeLog(path, maxSize, true)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cl.Close() })
		return cl
	}
	first, second, small := open(1<<20), open(1<<20), open(1)

	require.NoError(t, first.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
	require.NoError(t, second.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
	require.NoError(t, first.MarkProcessed("a", "p"))
	assert.Equal(t, []string{"b"}, unprocessedKeys(t, second))
	require.NoError(t, second.Rotate())
	require.NoError(t, small.RecordChange(ChangeEvent{Key: "c", Operation: "put"}))
	require.NoError(t, first.RecordChange(ChangeEvent{Key: "d", Operation: "put"}))
	assert.ElementsMatch(t, []string{"a", "b", "c", "d"}, storedKeys(t, path))

	require.NoError(t, first.Close())
	require.ErrorIs(t, first.MarkProcessed("d", "p"), ErrChangeLogClosed)
}

// A single change log closes its own file before a rename on every platform,
// and a rename that fails leaves a log that still works.
func TestRenameClosesOwnFile(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	failed := errors.New("rename failed")
	setRename(t, func(_, _ string) error {
		assert.Nil(t, cl.file)
		return failed
	})
	require.ErrorIs(t, cl.MarkProcessed("a", "p"), failed)
	require.ErrorIs(t, cl.Rotate(), failed)
	assertContent(t, path, lineA+"\n")

	setRename(t, os.Rename)
	require.NoError(t, cl.MarkProcessed("a", "p"))
	assert.Empty(t, unprocessedKeys(t, cl))
}

// A backup name that the system cannot look up is not taken for a free one. The
// log stays as it is, and it still works.
func TestRotateUnknownBackupName(t *testing.T) {
	// The name has room for .lock, but not for the time of a backup.
	path := filepath.Join(t.TempDir(), strings.Repeat("l", 248))
	if _, err := os.Lstat(path + ".1700000000"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Skipf("the system has no limit for the length of a name: %v", err)
	}
	cl := openLog(t, path, 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))

	renames := 0
	setRename(t, func(_, _ string) error {
		renames++
		return nil
	})
	require.Error(t, cl.Rotate())
	assert.Zero(t, renames)
	assert.Equal(t, []string{"a"}, unprocessedKeys(t, cl))
}

// writeAll records changes and marks them, with a rotation now and then, and
// returns the first error.
func writeAll(cl *JSONLChangeLog, writer string) error {
	for i := range 20 {
		key := fmt.Sprintf("%s-%d", writer, i)
		if err := cl.RecordChange(ChangeEvent{Key: key, Operation: "put"}); err != nil {
			return err
		}
		if err := cl.MarkProcessed(key, "p"); err != nil {
			return err
		}
		if i%8 == 7 {
			if err := cl.Rotate(); err != nil {
				return err
			}
		}
	}
	return nil
}

func keysOfWriters(writers ...string) (keys []string) {
	for _, writer := range writers {
		for i := range 20 {
			keys = append(keys, fmt.Sprintf("%s-%d", writer, i))
		}
	}
	return keys
}

// Records, rewrites and rotations through several handles lose no change.
func TestManyHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "changes.jsonl")
	names := []string{"one", "two", "three"}
	var writers sync.WaitGroup
	for _, name := range names {
		cl := openLog(t, path, 1<<20)
		writers.Go(func() { assert.NoError(t, writeAll(cl, name)) })
	}
	writers.Wait()
	assert.ElementsMatch(t, keysOfWriters(names...), storedKeys(t, path))
}

// The same holds for several processes.
func TestOtherProcesses(t *testing.T) {
	if path := os.Getenv(lockHelperEnv); path != "" {
		require.NoError(t, writeAll(openLog(t, path, 1<<20), fmt.Sprint(os.Getpid())))
		return
	}
	probe, err := os.Create(filepath.Join(t.TempDir(), "probe"))
	require.NoError(t, err)
	defer func() { _ = probe.Close() }()
	if err := lockFile(probe, true); err != nil {
		t.Skipf("no file locks: %v", err)
	}

	path := filepath.Join(t.TempDir(), "changes.jsonl")
	helpers := make([]*exec.Cmd, 3)
	outputs := make([]bytes.Buffer, len(helpers))
	var pids []string
	for i := range helpers {
		helper := exec.Command(os.Args[0], "-test.run=^TestOtherProcesses$") // #nosec G204 -- this test binary
		helper.Env = append(os.Environ(), lockHelperEnv+"="+path)
		helper.Stdout, helper.Stderr = &outputs[i], &outputs[i]
		require.NoError(t, helper.Start())
		helpers[i] = helper
		pids = append(pids, fmt.Sprint(helper.Process.Pid))
	}
	for i, helper := range helpers {
		err := helper.Wait()
		assert.NoError(t, err, outputs[i].String())
	}
	assert.ElementsMatch(t, keysOfWriters(pids...), storedKeys(t, path))
}

// A log opened through a symbolic link is the same log.
func TestChangeLogSymlink(t *testing.T) {
	first, path := openLogWith(t, lineA+"\n", 1<<20)
	link := filepath.Join(t.TempDir(), "link.jsonl")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	second := openLog(t, link, 1<<20)

	require.NoError(t, second.MarkProcessed("a", "p"))
	require.NoError(t, first.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
	assert.Equal(t, []string{"b"}, unprocessedKeys(t, second))
}

// All spellings of a path share the lock inside the process, which is the only
// one on a platform without file locks.
func TestAbsolutePath(t *testing.T) {
	resolve := func(path string) string {
		t.Helper()
		resolved, err := absolutePath(path)
		require.NoError(t, err)
		return resolved
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "dir")
	require.NoError(t, os.Mkdir(dir, 0o700))
	want := resolve(filepath.Join(dir, "log"))
	t.Chdir(dir)
	assert.Equal(t, want, resolve("log"))

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	assert.Equal(t, want, resolve(filepath.Join(link, "log")))
}

// A change log opened with a relative path keeps its file, its backups and the
// files beside it when the working directory changes.
func TestChangeLogRelativePath(t *testing.T) {
	for _, closeIdle := range []bool{false, true} {
		t.Run(fmt.Sprintf("closeIdle=%t", closeIdle), func(t *testing.T) {
			captureLog(t)
			dir, elsewhere := t.TempDir(), t.TempDir()
			path := filepath.Join(dir, "changes.jsonl")
			require.NoError(t, os.WriteFile(path, []byte(lineA+"\n"+cutLine), 0o600))

			t.Chdir(dir)
			cl, err := newJSONLChangeLog("changes.jsonl", 1<<20, closeIdle)
			require.NoError(t, err)
			t.Cleanup(func() { _ = cl.Close() })
			t.Chdir(elsewhere)

			require.NoError(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
			assert.Equal(t, []string{"a", "b"}, unprocessedKeys(t, openLog(t, path, 1<<20)))
			assertContent(t, path+".partial", cutLine+"\n")
			require.NoError(t, cl.MarkProcessed("a", "p"))
			require.NoError(t, cl.Rotate())
			assert.Equal(t, []string{"a", "b"}, storedKeys(t, path))

			assert.FileExists(t, path+".lock")
			strays, err := os.ReadDir(elsewhere)
			require.NoError(t, err)
			assert.Empty(t, strays)
		})
	}
}

// A relative path through a symbolic link names the file that the system finds
// there, also when ".." follows the link.
func TestChangeLogRelativePathThroughLink(t *testing.T) {
	_, path := openLogWith(t, lineA+"\n", 1<<20)
	dir := filepath.Join(filepath.Dir(path), "dir")
	require.NoError(t, os.Mkdir(dir, 0o700))
	t.Chdir(t.TempDir())
	if err := os.Symlink(dir, "link"); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	separator := string(filepath.Separator)
	relative := "link" + separator + ".." + separator + "changes.jsonl"
	if _, err := os.Stat(relative); err != nil {
		t.Skipf("the system does not follow the link first: %v", err)
	}
	assert.Equal(t, []string{"a"}, unprocessedKeys(t, openLog(t, relative, 1<<20)))
}

// A path through a directory that does not exist names no file, also when ".."
// follows it. No log is opened in the directory that is left after cleaning.
func TestChangeLogMissingDirectory(t *testing.T) {
	for _, closeIdle := range []bool{false, true} {
		t.Run(fmt.Sprintf("closeIdle=%t", closeIdle), func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			separator := string(filepath.Separator)
			for _, parent := range []string{"", dir + separator} {
				path := parent + "missing" + separator + ".." + separator + "changes.jsonl"
				_, err := newJSONLChangeLog(path, 1<<20, closeIdle)
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			files, err := os.ReadDir(dir)
			require.NoError(t, err)
			assert.Empty(t, files)
		})
	}
}
