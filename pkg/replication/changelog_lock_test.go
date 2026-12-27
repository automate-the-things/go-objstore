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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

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
		value, ok := changeLogLocks.Load(key)
		if !ok || value.(*sync.Mutex).TryLock() {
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
	if err := lockFile(probe); err != nil {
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
