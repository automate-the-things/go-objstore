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
func TestLockKey(t *testing.T) {
	dir := t.TempDir()
	want := lockKey(filepath.Join(dir, "log"))
	t.Chdir(dir)
	assert.Equal(t, want, lockKey("log"))

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	assert.Equal(t, want, lockKey(filepath.Join(link, "log")))
}
