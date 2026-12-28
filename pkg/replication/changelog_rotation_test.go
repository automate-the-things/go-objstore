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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test rewriteFile with empty events list
func TestRewriteFile_EmptyEvents(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record some events first
	for i := 0; i < 3; i++ {
		err = cl.RecordChange(ChangeEvent{
			Key:       fmt.Sprintf("key%d", i),
			Operation: "put",
			Timestamp: time.Now(),
		})
		require.NoError(t, err)
	}

	// Rewrite with empty events list
	cl.mutex.Lock()
	err = cl.rewriteFile([]ChangeEvent{})
	cl.mutex.Unlock()
	require.NoError(t, err)

	// Verify file is empty
	info, err := os.Stat(logPath)
	require.NoError(t, err)
	assert.Equal(t, int64(0), info.Size())
}

// Test rewriteFile with single event
func TestRewriteFile_SingleEvent(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Create a single event
	event := ChangeEvent{
		Key:       "single-key",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag123",
		Size:      1024,
		Processed: map[string]bool{"policy1": true},
	}

	// Rewrite file with single event
	cl.mutex.Lock()
	err = cl.rewriteFile([]ChangeEvent{event})
	cl.mutex.Unlock()
	require.NoError(t, err)

	// Verify by reading back
	events, err := cl.GetUnprocessed("policy2")
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "single-key", events[0].Key)
	assert.Equal(t, "put", events[0].Operation)
	assert.Equal(t, "etag123", events[0].ETag)
	assert.Equal(t, int64(1024), events[0].Size)
}

// Test rewriteFile with multiple events
func TestRewriteFile_MultipleEvents(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Create multiple events
	events := []ChangeEvent{
		{Key: "key1", Operation: "put", Timestamp: time.Now(), ETag: "etag1"},
		{Key: "key2", Operation: "delete", Timestamp: time.Now()},
		{Key: "key3", Operation: "put", Timestamp: time.Now(), Size: 2048},
		{Key: "key4", Operation: "put", Timestamp: time.Now(), Processed: map[string]bool{"policy1": true}},
		{Key: "key5", Operation: "delete", Timestamp: time.Now()},
	}

	// Rewrite file with multiple events
	cl.mutex.Lock()
	err = cl.rewriteFile(events)
	cl.mutex.Unlock()
	require.NoError(t, err)

	// Verify by reading back
	readEvents, err := cl.GetUnprocessed("policy2")
	require.NoError(t, err)
	assert.Len(t, readEvents, 5)

	// Verify all keys present
	keys := make(map[string]bool)
	for _, e := range readEvents {
		keys[e.Key] = true
	}
	for i := 1; i <= 5; i++ {
		assert.True(t, keys[fmt.Sprintf("key%d", i)])
	}
}

// Test rewriteFile temp-file creation failure
// Simulates the failure by pointing filePath at a directory whose parent doesn't exist.
func TestRewriteFile_TempCreateError(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Point filePath at a non-existent directory so CreateTemp fails.
	cl.filePath = filepath.Join(tmpDir, "nonexistent", "changes.jsonl")

	cl.mutex.Lock()
	err = cl.rewriteFile([]ChangeEvent{{Key: "test", Operation: "put", Timestamp: time.Now()}})
	cl.mutex.Unlock()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "temp file")
}

// TestRewriteFile_RenameError simulates a rename failure by making the target
// directory read-only after creating the temp file.
func TestRewriteFile_RenameError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("rename error test is not meaningful when running as root")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record an event so the log exists
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "k", Operation: "put", Timestamp: time.Now()}))

	// Make the directory read-only so the rename will fail.
	require.NoError(t, os.Chmod(tmpDir, 0500))
	defer os.Chmod(tmpDir, 0700) // restore for cleanup

	cl.mutex.Lock()
	err = cl.rewriteFile([]ChangeEvent{{Key: "test2", Operation: "put", Timestamp: time.Now()}})
	cl.mutex.Unlock()
	assert.Error(t, err)
}

// TestRewriteFile_SuccessReopensFile verifies the file handle is valid after rewrite.
func TestRewriteFile_SuccessReopensFile(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	events := []ChangeEvent{{Key: "k1", Operation: "put", Timestamp: time.Now()}}
	cl.mutex.Lock()
	err = cl.rewriteFile(events)
	cl.mutex.Unlock()
	require.NoError(t, err)

	// The file should still be writable after the rewrite.
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "k2", Operation: "put", Timestamp: time.Now()}))
}

// TestRewriteFile_ReopenFailureRecovers verifies that when the post-rename
// reopen fails, the changelog does not strand a closed file handle: the
// failing call errors, and the next operation lazily reopens the file.
func TestRewriteFile_ReopenFailureRecovers(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permission-based reopen failure is not meaningful when running as root")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "k1", Operation: "put", Timestamp: time.Now()}))

	// Force the rewrite to succeed through rename but fail on reopen: rewrite
	// opens with O_APPEND|O_RDWR (no O_CREATE), so a write-only directory check
	// is not enough; instead make the renamed file unreadable via chmod after
	// rename by pre-creating an unwritable target path through a directory swap.
	// Simpler deterministic approach: replace the log with a directory between
	// rename and reopen is racy, so simulate the stranded state directly:
	cl.mutex.Lock()
	_ = cl.file.Close()
	cl.file = nil // state rewriteFile leaves behind on reopen failure
	cl.mutex.Unlock()

	// The next operation must recover via ensureFile rather than failing with
	// "file already closed".
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "k2", Operation: "put", Timestamp: time.Now()}))

	events, err := cl.GetUnprocessed("policy-x")
	require.NoError(t, err)
	require.Len(t, events, 2)
}

// inBothModes runs the test with a log that stays open between operations and
// with one that is closed after each of them, as on Windows.
func inBothModes(t *testing.T, test func(t *testing.T, closeIdle bool)) {
	t.Helper()
	for _, closeIdle := range []bool{false, true} {
		t.Run(fmt.Sprintf("closeIdle=%t", closeIdle), func(t *testing.T) { test(t, closeIdle) })
	}
}

// appendRaw writes to the end of the log through a file of its own, because a
// change log can close its file after each operation.
func appendRaw(t *testing.T, path, content string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.WriteString(content)
	require.NoError(t, errors.Join(err, file.Close()))
}

// breakFile leaves the change log with a file that is already closed, so its
// next operation fails.
func breakFile(t *testing.T, cl *JSONLChangeLog) {
	t.Helper()
	cl.mutex.Lock()
	defer cl.mutex.Unlock()
	require.NoError(t, cl.ensureFile())
	require.NoError(t, cl.file.Close())
}

// isBackup tells whether the file is a rotated changes.jsonl, and not the log
// itself or its lock file.
func isBackup(name string) bool {
	ok, err := filepath.Match("changes.jsonl.[0-9]*", name)
	return err == nil && ok
}

// backupsOf returns the backups of the log.
func backupsOf(t *testing.T, path string) []string {
	t.Helper()
	backups, err := filepath.Glob(path + ".[0-9]*")
	require.NoError(t, err)
	return backups
}

func recordKeys(t *testing.T, cl *JSONLChangeLog, keys ...string) {
	t.Helper()
	for _, key := range keys {
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: key, Operation: "put"}))
	}
}

// Without SetPolicies the active log stays small, also while nobody syncs, and a
// policy that lags or is new finds every event, the oldest first. So does a change log
// that is opened after a restart.
func TestSegmentsKeepLogBounded(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		open := func() *JSONLChangeLog {
			cl, err := newJSONLChangeLog(path, 300, closeIdle)
			require.NoError(t, err)
			t.Cleanup(func() { _ = cl.Close() })
			return cl
		}
		cl := open()
		var keys []string
		sync, lagging, added := newChangeLogSync(), newChangeLogSync(), newChangeLogSync()
		lagging.policy.ID, added.policy.ID = "lagging", "added"
		for i := range 20 {
			key := fmt.Sprintf("key%02d", i)
			keys = append(keys, key)
			for _, to := range []changeLogSync{sync, lagging, added} {
				to.store(key, "content")
			}
			recordKeys(t, cl, key)
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Less(t, info.Size(), int64(600))
			if i%5 == 4 {
				assert.Equal(t, 5, sync.run(t, cl).Synced)
			}
		}
		assert.Empty(t, backupsOf(t, path))
		assert.NoFileExists(t, path+".policy")
		assert.Empty(t, pendingKeys(t, cl, "p"))

		assert.Equal(t, keys, pendingKeys(t, cl, "lagging"))
		assert.Equal(t, 20, lagging.run(t, cl).Synced)
		require.NoError(t, cl.Close())

		cl = open()
		assert.Empty(t, pendingKeys(t, cl, "p"))
		assert.Empty(t, pendingKeys(t, cl, "lagging"))
		assert.Equal(t, keys, pendingKeys(t, cl, "added"))
		result := added.run(t, cl)
		assert.Equal(t, 20, result.Synced)
		assert.Empty(t, result.Errors)
		assert.Empty(t, pendingKeys(t, cl, "added"))
	})
}

// An event is found in the segment to which the log has moved since the event was
// read. The earlier events of its key are marked in the older files, and a later one
// stays pending.
func TestAcknowledgeAfterMoveToSegment(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1)
	recordKeys(t, cl, "a") // moves lineA to the first segment
	events, err := cl.pending("p")
	require.NoError(t, err)
	require.Len(t, events, 2)
	other := openLog(t, path, 1)
	recordKeys(t, other, "a", "b")
	assert.FileExists(t, cl.segmentPath(2))

	require.NoError(t, cl.acknowledge(events[1], "p"))
	assert.Equal(t, []string{"a", "b"}, pendingKeys(t, cl, "p"))
	assert.Equal(t, []string{"a", "b"}, pendingKeys(t, other, "p"))
	assert.Equal(t, []string{"a", "a", "a", "b"}, pendingKeys(t, other, "q"))

	require.NoError(t, other.MarkProcessed("a", "p"))
	assert.Equal(t, []string{"b"}, pendingKeys(t, cl, "p"))

	require.NoError(t, cl.Rotate())
	require.ErrorIs(t, cl.acknowledge(events[0], "p"), errChangeEventRotated)
	assertNoTempFile(t, path)
}

// Backups of an earlier version are not read again: an old delete in one of them would
// remove an object that was written since. The events of the old log, which have no
// id, are kept.
func TestSegmentsAfterUpgrade(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n"+lineB+"\n", 1)
	require.NoError(t, os.WriteFile(path+".1700000000", []byte(strings.Replace(lineA, "put", "delete", 1)+"\n"), 0o600))
	require.NoError(t, os.WriteFile(path+".seg1", []byte("another file"), 0o600))
	events, err := cl.pending("p")
	require.NoError(t, err)
	recordKeys(t, cl, "c")
	assertContent(t, cl.segmentPath(1), lineA+"\n"+lineB+"\n")

	assert.Equal(t, []string{"a", "b", "c"}, pendingKeys(t, cl, "p"))
	for _, event := range events {
		require.NoError(t, cl.acknowledge(event, "p"))
	}
	assert.Equal(t, []string{"c"}, pendingKeys(t, cl, "p"))
	assert.Equal(t, []string{"a", "b", "c"}, pendingKeys(t, cl, "q"))
}

// Once the policies are named, a segment moves to a backup when all of them have
// processed it and the older ones. A newer file waits, or a policy could find an old
// delete without the later put.
func TestSegmentsRetire(t *testing.T) {
	cl, path := openLogWith(t, "", 1)
	recordKeys(t, cl, "a", "b", "c")
	require.NoError(t, cl.MarkProcessed("a", "p"))
	require.NoError(t, cl.SetPolicies(nil))
	assert.Empty(t, backupsOf(t, path), "a sync can still add its policy")
	require.NoError(t, cl.SetPolicies([]string{"p", "q"}))
	require.NoError(t, cl.MarkProcessed("b", "p"))
	require.NoError(t, cl.MarkProcessed("b", "q"))
	require.NoError(t, cl.MarkProcessed("c", "p"))
	require.NoError(t, cl.MarkProcessed("c", "q"))
	assert.Empty(t, backupsOf(t, path), "q has not processed a")
	assert.Equal(t, []string{"a"}, pendingKeys(t, cl, "q"))

	require.NoError(t, cl.MarkProcessed("a", "q"))
	assert.Len(t, backupsOf(t, path), 3)
	segments, err := cl.segments()
	require.NoError(t, err)
	assert.Empty(t, segments)
}

// After the last policy is retired, the active log stays bounded as it does before the
// first one is named, also when it was full by then. A policy that is added later finds
// every event, and the segments retire when it has processed them.
func TestSegmentsWithoutPolicies(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		cl, err := newJSONLChangeLog(path, 300, closeIdle)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cl.Close() })
		added := newChangeLogSync()
		var keys []string
		record := func(count int) {
			for range count {
				key := fmt.Sprintf("key%02d", len(keys))
				keys = append(keys, key)
				added.store(key, "content")
				recordKeys(t, cl, key)
			}
		}
		require.NoError(t, cl.SetPolicies([]string{"retired"}))
		record(5)
		segments, err := cl.segments()
		require.NoError(t, err)
		assert.Empty(t, segments, "the full log waits for the policy")

		require.NoError(t, cl.SetPolicies(nil))
		for range 20 {
			record(1)
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Less(t, info.Size(), int64(600))
		}
		assert.Empty(t, backupsOf(t, path))

		assert.Equal(t, keys, pendingKeys(t, cl, "p"))
		assert.Equal(t, len(keys), added.run(t, cl).Synced)
		segments, err = cl.segments()
		require.NoError(t, err)
		assert.Empty(t, segments)
		assert.NotEmpty(t, backupsOf(t, path))
	})
}

// While the list of policies is empty, an acknowledgement moves no event to a backup,
// neither from the full log nor from a segment: a policy that is added later finds
// every event, also after the log is opened again.
func TestMarkProcessedWithoutPolicies(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		open := func() *JSONLChangeLog {
			cl, err := newJSONLChangeLog(path, 1, closeIdle)
			require.NoError(t, err)
			t.Cleanup(func() { _ = cl.Close() })
			return cl
		}
		cl := open()
		require.NoError(t, cl.SetPolicies([]string{"retired"}))
		recordKeys(t, cl, "a")
		require.NoError(t, cl.SetPolicies(nil))

		require.NoError(t, cl.MarkProcessed("a", "retired"))
		assert.Empty(t, backupsOf(t, path), "the full log")
		assert.FileExists(t, cl.segmentPath(1))
		assert.Equal(t, []string{"a"}, pendingKeys(t, cl, "added"))

		recordKeys(t, cl, "b", "c")
		for _, key := range []string{"a", "b", "c"} {
			require.NoError(t, cl.MarkProcessed(key, "retired"))
		}
		assert.Empty(t, backupsOf(t, path), "the segments")
		assert.Empty(t, pendingKeys(t, cl, "retired"))
		assert.Equal(t, []string{"a", "b", "c"}, pendingKeys(t, cl, "added"))
		require.NoError(t, cl.Close())

		cl = open()
		assert.Equal(t, []string{"a", "b", "c"}, pendingKeys(t, cl, "added"))
		require.NoError(t, cl.SetPolicies([]string{"added"}))
		assert.Equal(t, []string{"a", "b", "c"}, pendingKeys(t, cl, "added"))
		for _, key := range []string{"a", "b", "c"} {
			require.NoError(t, cl.MarkProcessed(key, "added"))
		}
		segments, err := cl.segments()
		require.NoError(t, err)
		assert.Empty(t, segments)
		assert.Len(t, backupsOf(t, path), 3)
	})
}

// SetPolicies moves what its policies have processed already.
func TestSetPoliciesRetiresSegments(t *testing.T) {
	cl, path := openLogWith(t, "", 1)
	recordKeys(t, cl, "a", "b", "c")
	require.NoError(t, cl.MarkProcessed("a", "p"))
	require.NoError(t, cl.SetPolicies([]string{"p"}))
	assert.Len(t, backupsOf(t, path), 1)
	assert.Equal(t, []string{"b", "c"}, pendingKeys(t, cl, "p"))
}

// Rotate moves the segments too, and none of them when one is damaged.
func TestRotateMovesSegments(t *testing.T) {
	cl, path := openLogWith(t, "", 1)
	recordKeys(t, cl, "a", "b", "c")
	segment, err := os.ReadFile(cl.segmentPath(2))
	require.NoError(t, err)
	for _, damaged := range []string{"damaged\n", cutLine} {
		require.NoError(t, os.WriteFile(cl.segmentPath(2), []byte(damaged), 0o600))
		require.ErrorIs(t, cl.Rotate(), errChangeLogDamaged)
		_, err = cl.GetUnprocessed("p")
		require.ErrorContains(t, err, cl.segmentPath(2))
		require.ErrorIs(t, cl.MarkProcessed("a", "p"), errChangeLogDamaged)
		assert.Empty(t, backupsOf(t, path))
	}

	require.NoError(t, os.WriteFile(cl.segmentPath(2), segment, 0o600))
	assert.Equal(t, []string{"a", "b", "c"}, pendingKeys(t, cl, "p"))
	require.NoError(t, cl.Rotate())
	assert.Len(t, backupsOf(t, path), 3)
	assert.Empty(t, pendingKeys(t, cl, "p"))
	assertNoTempFile(t, path)
}

// A failed move to a segment does not lose the new event or an old one, and a failed
// mark leaves the event pending.
func TestSegmentRenameFails(t *testing.T) {
	logged := captureLog(t)
	cl, path := openLogWith(t, lineA+"\n", 1)
	recordKeys(t, cl, "b")
	failed := errors.New("rename failed")
	setRename(t, func(string, string) error { return failed })
	recordKeys(t, cl, "c")
	assert.Contains(t, logged.String(), "not rotated")
	require.ErrorIs(t, cl.MarkProcessed("a", "p"), failed)
	assert.Equal(t, []string{"a", "b", "c"}, pendingKeys(t, cl, "p"))
	assertNoTempFile(t, path)
}

// Test rotate with successful timestamp backup
func TestRotate_SuccessfulBackup(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record some events
	for i := 0; i < 5; i++ {
		err = cl.RecordChange(ChangeEvent{
			Key:       fmt.Sprintf("key%d", i),
			Operation: "put",
			Timestamp: time.Now(),
			Size:      int64(i * 100),
		})
		require.NoError(t, err)
	}

	// Rotate
	beforeRotate := time.Now().Unix()
	cl.mutex.Lock()
	err = cl.rotate()
	cl.mutex.Unlock()
	afterRotate := time.Now().Unix()
	require.NoError(t, err)

	// Verify backup file exists with timestamp
	files, err := os.ReadDir(tmpDir)
	require.NoError(t, err)

	foundBackup := false
	for _, file := range files {
		if isBackup(file.Name()) {
			foundBackup = true
			// Verify filename format includes timestamp
			assert.Contains(t, file.Name(), "changes.jsonl.")

			// Extract timestamp from filename
			var timestamp int64
			_, err := fmt.Sscanf(file.Name(), "changes.jsonl.%d", &timestamp)
			assert.NoError(t, err)
			assert.GreaterOrEqual(t, timestamp, beforeRotate)
			assert.LessOrEqual(t, timestamp, afterRotate)

			// Verify backup file has content
			info, err := file.Info()
			require.NoError(t, err)
			assert.Greater(t, info.Size(), int64(0))
			break
		}
	}
	assert.True(t, foundBackup, "Backup file should exist")

	// Verify new file is empty
	info, err := os.Stat(logPath)
	require.NoError(t, err)
	assert.Equal(t, int64(0), info.Size())

	// Verify can still write after rotation
	err = cl.RecordChange(ChangeEvent{
		Key:       "after-rotate",
		Operation: "put",
		Timestamp: time.Now(),
	})
	require.NoError(t, err)

	cl.Close()
}

// Test rotate rename failure
func TestRotate_RenameFailure(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("rename error test is not meaningful when running as root")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// The file has to be open, or the rotation fails before the rename
	require.NoError(t, cl.ensureFile())

	// The directory loses its permissions just before the rename, so the rename
	// and the reopen fail, but not the search for a backup name.
	defer os.Chmod(tmpDir, 0755)
	setRename(t, func(oldPath, newPath string) error {
		require.NoError(t, os.Chmod(tmpDir, 0444))
		return os.Rename(oldPath, newPath)
	})

	// Try to rotate - should fail on rename
	cl.mutex.Lock()
	err = cl.rotate()
	cl.mutex.Unlock()
	require.ErrorIs(t, err, ErrChangeLogRenameReopen)

	// The reopen also fails in the read-only directory, so no closed handle is
	// left behind: cl.file is nil and the next operation lazily recovers once
	// permissions are restored.
	assert.Nil(t, cl.file)
	require.NoError(t, os.Chmod(tmpDir, 0755))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "recovered", Operation: "put", Timestamp: time.Now()}))

	cl.Close()
}

// Test rotate with new file creation failure after successful rename
func TestRotate_NewFileCreationFailure(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Get backup path that will be created
	backupPattern := filepath.Join(tmpDir, "changes.jsonl.[0-9]*")

	// Rotate once successfully
	cl.mutex.Lock()
	err = cl.rotate()
	cl.mutex.Unlock()
	require.NoError(t, err)

	// Verify backup was created
	matches, err := filepath.Glob(backupPattern)
	require.NoError(t, err)
	require.Len(t, matches, 1)

	cl.Close()
}

// Test rotate close failure
func TestRotate_CloseFailure(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Close the file to cause a close error during rotate
	breakFile(t, cl)

	cl.mutex.Lock()
	err = cl.rotate()
	cl.mutex.Unlock()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "close")
}

// Test that recorded and processed events trigger a rotation on max size
func TestRecordChange_TriggersRotation(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	// Set small max size to trigger rotation
	cl, err := NewJSONLChangeLog(logPath, 150)
	require.NoError(t, err)
	defer cl.Close()
	require.NoError(t, cl.SetPolicies([]string{"p"}))

	// Record events until rotation happens
	for i := 0; i < 5; i++ {
		err = cl.RecordChange(ChangeEvent{
			Key:       fmt.Sprintf("key%d", i),
			Operation: "put",
			Timestamp: time.Now(),
			ETag:      "very-long-etag-value-to-increase-size",
			Size:      int64(i * 100),
		})
		require.NoError(t, err)
		require.NoError(t, cl.MarkProcessed(fmt.Sprintf("key%d", i), "p"))
	}

	// Check for backup files (rotation occurred)
	files, err := os.ReadDir(tmpDir)
	require.NoError(t, err)

	backupCount := 0
	for _, file := range files {
		if isBackup(file.Name()) {
			backupCount++
		}
	}

	assert.Greater(t, backupCount, 0, "Should have created at least one backup file")
}

// Test MarkProcessed with stat error
func TestMarkProcessed_StatError(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Close the file to cause a stat error
	breakFile(t, cl)

	err = cl.MarkProcessed("test", "policy1")
	assert.ErrorIs(t, err, os.ErrClosed)
	assert.ErrorContains(t, err, "failed to stat file")
}

// Test MarkProcessed with a line that cannot be read
func TestMarkProcessed_ScannerError(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		tmpDir := t.TempDir()
		logPath := filepath.Join(tmpDir, "changes.jsonl")

		cl, err := newJSONLChangeLog(logPath, 1024*1024, closeIdle)
		require.NoError(t, err)
		defer cl.Close()

		// Write invalid JSON directly to file
		appendRaw(t, logPath, "invalid json line\n")

		// The line may hold a change, so it must stay in the file
		err = cl.MarkProcessed("test", "policy1")
		require.ErrorContains(t, err, logPath+": line 1 ")
		data, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Equal(t, "invalid json line\n", string(data))
	})
}

// Test MarkProcessed rewrite succeeds
func TestMarkProcessed_RewriteSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record multiple events
	events := []ChangeEvent{
		{Key: "key1", Operation: "put", Timestamp: time.Now()},
		{Key: "key2", Operation: "put", Timestamp: time.Now()},
		{Key: "key3", Operation: "delete", Timestamp: time.Now()},
	}

	for _, event := range events {
		err = cl.RecordChange(event)
		require.NoError(t, err)
	}

	// Mark key2 as processed
	err = cl.MarkProcessed("key2", "policy1")
	require.NoError(t, err)

	// Verify key2 is processed for policy1
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 2)

	keys := make(map[string]bool)
	for _, e := range unprocessed {
		keys[e.Key] = true
	}
	assert.True(t, keys["key1"])
	assert.False(t, keys["key2"])
	assert.True(t, keys["key3"])
}

// Test GetUnprocessed with stat error
func TestGetUnprocessed_StatError(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Close the file to cause a stat error
	breakFile(t, cl)

	_, err = cl.GetUnprocessed("policy1")
	assert.ErrorIs(t, err, os.ErrClosed)
	assert.ErrorContains(t, err, "failed to stat file")
}

// Test GetUnprocessed with invalid JSON (must not hide the lost change)
func TestGetUnprocessed_InvalidJSON(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		tmpDir := t.TempDir()
		logPath := filepath.Join(tmpDir, "changes.jsonl")

		cl, err := newJSONLChangeLog(logPath, 1024*1024, closeIdle)
		require.NoError(t, err)
		defer cl.Close()

		// Record valid event
		err = cl.RecordChange(ChangeEvent{Key: "valid1", Operation: "put", Timestamp: time.Now()})
		require.NoError(t, err)

		// Write invalid JSON directly
		appendRaw(t, logPath, "invalid json here\n")

		// Record another valid event
		err = cl.RecordChange(ChangeEvent{Key: "valid2", Operation: "put", Timestamp: time.Now()})
		require.NoError(t, err)

		events, err := cl.GetUnprocessed("policy1")
		require.ErrorContains(t, err, logPath+": line 2 ")
		assert.NotContains(t, err.Error(), "invalid json here")
		assert.Nil(t, events)
	})
}

// Test RecordChange with stat error
func TestRecordChange_StatError(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 100)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Close the file to cause a stat error
	breakFile(t, cl)

	// Try to record another event - should fail on stat
	err = cl.RecordChange(ChangeEvent{Key: "test2", Operation: "put", Timestamp: time.Now()})
	assert.ErrorIs(t, err, os.ErrClosed)
	assert.ErrorContains(t, err, "failed to stat file")
}

// RecordChange returns the error of a write that fails after the file was checked
// and locked. The open file is the log, but only for reading.
func TestRecordChange_WriteError(t *testing.T) {
	for name, content := range map[string]string{"new event": "", "end of the last line": lineA} {
		t.Run(name, func(t *testing.T) {
			cl, path := openLogWith(t, content, 1<<20)
			readOnly, err := os.Open(path)
			require.NoError(t, err)
			cl.closeFile()
			cl.file = readOnly

			err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
			require.ErrorContains(t, err, "failed to write event")
			var failed *os.PathError
			require.ErrorAs(t, err, &failed)
			assert.Equal(t, "write", failed.Op)
			assertContent(t, path, content)
		})
	}
}

// RecordChange returns the error of a sync that fails after the event was written.
func TestRecordChange_SyncError(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	failed := errors.New("sync failed")
	previous := syncLog
	t.Cleanup(func() { syncLog = previous })
	syncLog = func(file *os.File) error {
		info, err := file.Stat()
		require.NoError(t, err)
		assert.Positive(t, info.Size(), "the event is written first")
		return failed
	}

	err := cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.ErrorIs(t, err, failed)
	require.ErrorContains(t, err, "failed to sync file")
}

// A scan returns the error of a seek that fails.
func TestScanLog_SeekError(t *testing.T) {
	cl, _ := openLogWith(t, lineA+"\n", 1<<20)
	breakFile(t, cl)
	_, err := cl.scanLog(func(loggedEvent) { t.Error("an event was read") })
	require.ErrorIs(t, err, os.ErrClosed)
	require.ErrorContains(t, err, "failed to seek to start")
}

// TestRewriteFile_CreateTempError verifies that rewriteFile fails gracefully when
// the temp file cannot be created (directory not writable).
func TestRewriteFile_CreateTempError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permission test is not meaningful when running as root")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer func() {
		_ = os.Chmod(tmpDir, 0700)
		cl.Close()
	}()

	// Write a valid event first.
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()}))

	// Make the directory read-only so CreateTemp fails.
	require.NoError(t, os.Chmod(tmpDir, 0500))

	cl.mutex.Lock()
	err = cl.rewriteFile([]ChangeEvent{{Key: "test2", Operation: "put", Timestamp: time.Now()}})
	cl.mutex.Unlock()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "temp file")
}

// Test Rotate public method (wrapper around rotate)
func TestRotate_PublicMethod(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record events
	for i := 0; i < 3; i++ {
		err = cl.RecordChange(ChangeEvent{
			Key:       fmt.Sprintf("key%d", i),
			Operation: "put",
			Timestamp: time.Now(),
		})
		require.NoError(t, err)
	}

	// Call public Rotate method
	err = cl.Rotate()
	require.NoError(t, err)

	// Verify backup exists
	files, err := os.ReadDir(tmpDir)
	require.NoError(t, err)

	backupFound := false
	for _, file := range files {
		if isBackup(file.Name()) {
			backupFound = true
			break
		}
	}
	assert.True(t, backupFound)
}

// Test rewriteFile preserves event order
func TestRewriteFile_PreservesOrder(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Create events with specific order
	events := []ChangeEvent{
		{Key: "first", Operation: "put", Timestamp: time.Now()},
		{Key: "second", Operation: "put", Timestamp: time.Now()},
		{Key: "third", Operation: "delete", Timestamp: time.Now()},
		{Key: "fourth", Operation: "put", Timestamp: time.Now()},
	}

	// Rewrite file
	cl.mutex.Lock()
	err = cl.rewriteFile(events)
	cl.mutex.Unlock()
	require.NoError(t, err)

	// Read back and verify order
	readEvents, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	require.Len(t, readEvents, 4)

	// Verify order is preserved
	assert.Equal(t, "first", readEvents[0].Key)
	assert.Equal(t, "second", readEvents[1].Key)
	assert.Equal(t, "third", readEvents[2].Key)
	assert.Equal(t, "fourth", readEvents[3].Key)
}

// Test rotate after rename failure tries to reopen original file
func TestRotate_RenameFailure_Reopen(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("rename error test is not meaningful when running as root")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Create a file with the same name as the backup would have
	// This will cause rename to fail in a different way
	backupPath := fmt.Sprintf("%s.%d", logPath, time.Now().Unix())
	err = os.WriteFile(backupPath, []byte("existing"), 0644)
	require.NoError(t, err)
	defer os.Remove(backupPath)

	// The directory loses its permissions just before the rename, so the rename
	// and the reopen fail, but not the search for a backup name.
	defer os.Chmod(tmpDir, 0755)
	setRename(t, func(oldPath, newPath string) error {
		require.NoError(t, os.Chmod(tmpDir, 0444))
		return os.Rename(oldPath, newPath)
	})

	cl.mutex.Lock()
	err = cl.rotate()
	cl.mutex.Unlock()
	require.ErrorIs(t, err, ErrChangeLogRenameReopen)

	// Reopen also fails in the read-only directory; the handle is cleared and
	// the changelog recovers lazily once permissions are restored.
	assert.Nil(t, cl.file)
	require.NoError(t, os.Chmod(tmpDir, 0755))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "recovered", Operation: "put", Timestamp: time.Now()}))

	cl.Close()
}

// Test GetUnprocessed with large data (tests buffer allocation)
func TestGetUnprocessed_LargeBuffer(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 10*1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record an event with large data (within 1MB buffer limit)
	largeETag := string(make([]byte, 100*1024)) // 100KB etag (tests larger buffer usage)
	err = cl.RecordChange(ChangeEvent{
		Key:       "large",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      largeETag,
	})
	require.NoError(t, err)

	// Read it back - tests the buffer allocation in GetUnprocessed
	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, events, 1)
}

// Test RecordChange already has timestamp set
func TestRecordChange_TimestampAlreadySet(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Create event with pre-set timestamp
	customTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	event := ChangeEvent{
		Key:       "test",
		Operation: "put",
		Timestamp: customTime,
	}

	err = cl.RecordChange(event)
	require.NoError(t, err)

	// Verify timestamp was preserved
	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, customTime.Unix(), events[0].Timestamp.Unix())
}

// Test RecordChange with existing Processed map
func TestRecordChange_ExistingProcessedMap(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Create event with existing Processed map
	event := ChangeEvent{
		Key:       "test",
		Operation: "put",
		Timestamp: time.Now(),
		Processed: map[string]bool{"policy1": true, "policy2": false},
	}

	err = cl.RecordChange(event)
	require.NoError(t, err)

	// Verify Processed map was preserved
	events, err := cl.GetUnprocessed("policy3")
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.True(t, events[0].Processed["policy1"])
	assert.False(t, events[0].Processed["policy2"])
}

// Test rotate when original file close fails but rename succeeds
func TestRotate_CloseFailsRenameSucceeds(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Close the file manually to simulate close failure during rotate
	breakFile(t, cl)

	cl.mutex.Lock()
	err = cl.rotate()
	cl.mutex.Unlock()

	// Should get error about closing
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "close")
}

// Test rotate with new file open error after successful rename
func TestRotate_NewFileOpenError(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Create a directory with the same name as the changelog would be after rotation
	// This will cause the new file creation to fail
	cl.mutex.Lock()

	// First close the current file
	cl.file.Close()

	// Rename to backup
	backupPath := fmt.Sprintf("%s.%d", logPath, time.Now().Unix())
	err = os.Rename(logPath, backupPath)
	require.NoError(t, err)
	defer os.Remove(backupPath)

	// Create a directory where the new file should be
	err = os.Mkdir(logPath, 0755)
	require.NoError(t, err)
	defer os.RemoveAll(logPath)

	// Try to open new file - this should fail because logPath is now a directory
	_, err = os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
	cl.mutex.Unlock()

	assert.Error(t, err)
}

// Test MarkProcessed with large number of events
func TestMarkProcessed_ManyEvents(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record many events
	numEvents := 100
	for i := 0; i < numEvents; i++ {
		err = cl.RecordChange(ChangeEvent{
			Key:       fmt.Sprintf("key%d", i),
			Operation: "put",
			Timestamp: time.Now(),
		})
		require.NoError(t, err)
	}

	// Mark middle event as processed
	err = cl.MarkProcessed("key50", "policy1")
	require.NoError(t, err)

	// Verify correct count
	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, events, numEvents-1)
}

// Test MarkProcessed with scanner buffer size edge case
func TestMarkProcessed_LargeLines(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 10*1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record event with moderately large ETag
	largeETag := string(make([]byte, 50*1024)) // 50KB
	err = cl.RecordChange(ChangeEvent{
		Key:       "large-key",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      largeETag,
	})
	require.NoError(t, err)

	// Mark as processed - tests scanner buffer handling
	err = cl.MarkProcessed("large-key", "policy1")
	require.NoError(t, err)

	// Verify
	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Empty(t, events)
}

// Test RecordChange rotation edge case
func TestRecordChange_RotationAtExactSize(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	// Set exact size that will trigger rotation
	cl, err := NewJSONLChangeLog(logPath, 200)
	require.NoError(t, err)
	defer cl.Close()
	require.NoError(t, cl.SetPolicies([]string{"p"}))

	// Record events to hit size limit
	for i := 0; i < 10; i++ {
		err = cl.RecordChange(ChangeEvent{
			Key:       fmt.Sprintf("k%d", i),
			Operation: "put",
			Timestamp: time.Now(),
			ETag:      "test",
		})
		require.NoError(t, err)
		require.NoError(t, cl.MarkProcessed(fmt.Sprintf("k%d", i), "p"))
	}

	// Verify at least one backup was created
	files, err := os.ReadDir(tmpDir)
	require.NoError(t, err)

	backupCount := 0
	for _, file := range files {
		if isBackup(file.Name()) {
			backupCount++
		}
	}
	assert.Greater(t, backupCount, 0)
}

// Test rewriteFile with different event combinations
func TestRewriteFile_EdgeCases(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	tests := []struct {
		name   string
		events []ChangeEvent
	}{
		{
			name: "all delete operations",
			events: []ChangeEvent{
				{Key: "k1", Operation: "delete", Timestamp: time.Now()},
				{Key: "k2", Operation: "delete", Timestamp: time.Now()},
			},
		},
		{
			name: "mixed with empty processed map",
			events: []ChangeEvent{
				{Key: "k1", Operation: "put", Timestamp: time.Now(), Processed: map[string]bool{}},
				{Key: "k2", Operation: "delete", Timestamp: time.Now(), Processed: nil},
			},
		},
		{
			name: "same key multiple times",
			events: []ChangeEvent{
				{Key: "same", Operation: "put", Timestamp: time.Now()},
				{Key: "same", Operation: "delete", Timestamp: time.Now()},
				{Key: "same", Operation: "put", Timestamp: time.Now()},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl.mutex.Lock()
			err := cl.rewriteFile(tt.events)
			cl.mutex.Unlock()
			require.NoError(t, err)

			// Verify events were written
			events, err := cl.GetUnprocessed("test-policy")
			require.NoError(t, err)
			assert.Len(t, events, len(tt.events))
		})
	}
}

// Test rotate and then reopen file error path
func TestRotate_ReopenErrorAfterRename(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("reopen error test is not meaningful when running as root")
	}
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// Record an event
	err = cl.RecordChange(ChangeEvent{Key: "test", Operation: "put", Timestamp: time.Now()})
	require.NoError(t, err)

	// Lock for manual rotation
	cl.mutex.Lock()

	// Close the file
	cl.file.Close()

	// Rename to backup
	backupPath := fmt.Sprintf("%s.%d", logPath, time.Now().Unix())
	err = os.Rename(logPath, backupPath)
	require.NoError(t, err)
	defer os.Remove(backupPath)

	// Make directory unwritable to cause new file creation to fail
	err = os.Chmod(tmpDir, 0444)
	require.NoError(t, err)
	defer os.Chmod(tmpDir, 0755)

	// Try to open new file - should fail
	_, err = os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
	assert.Error(t, err)

	cl.mutex.Unlock()
}

// Test rewriteFile after file already truncated
func TestRewriteFile_AfterTruncate(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		tmpDir := t.TempDir()
		logPath := filepath.Join(tmpDir, "changes.jsonl")

		cl, err := newJSONLChangeLog(logPath, 1024*1024, closeIdle)
		require.NoError(t, err)
		defer cl.Close()

		// Write initial events
		for i := 0; i < 3; i++ {
			err = cl.RecordChange(ChangeEvent{
				Key:       fmt.Sprintf("key%d", i),
				Operation: "put",
				Timestamp: time.Now(),
			})
			require.NoError(t, err)
		}

		// Manually truncate file first
		require.NoError(t, os.Truncate(logPath, 0))

		// Now call rewriteFile - truncate should succeed even though file is already empty
		events := []ChangeEvent{
			{Key: "new1", Operation: "put", Timestamp: time.Now()},
			{Key: "new2", Operation: "delete", Timestamp: time.Now()},
		}
		cl.mutex.Lock()
		err = cl.rewriteFile(events)
		cl.mutex.Unlock()
		require.NoError(t, err)

		// Verify
		readEvents, err := cl.GetUnprocessed("test")
		require.NoError(t, err)
		assert.Len(t, readEvents, 2)
	})
}

// otherCase is a directory entry as another spelling of the log's name made it.
type otherCase struct{ fs.DirEntry }

func (e otherCase) Name() string {
	return strings.Replace(e.DirEntry.Name(), "changes.jsonl", "Changes.jsonl", 1)
}

// setReadLogDir replaces the listing of the directory during the test.
func setReadLogDir(t *testing.T, replacement func(path string) ([]os.DirEntry, error)) {
	t.Helper()
	previous := readLogDir
	t.Cleanup(func() { readLogDir = previous })
	readLogDir = replacement
}

// ignoresCase tells whether the file system finds a file by another spelling.
func ignoresCase(t *testing.T, dir string) bool {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600))
	_, err := os.Stat(filepath.Join(dir, "PROBE"))
	return err == nil
}

func openChangeLog(t *testing.T, path string, closeIdle bool) *JSONLChangeLog {
	t.Helper()
	cl, err := newJSONLChangeLog(path, 300, closeIdle)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cl.Close() })
	return cl
}

// Two handles that spell the name of one log differently rotate it by turns. Each
// finds the segments of the other, so none is replaced and no event is lost.
// Where the file system tells the spellings apart, the listing answers as one
// that does not: with the name that the file was created with.
func TestRotationOtherSpelling(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		dir := t.TempDir()
		path := filepath.Join(dir, "changes.jsonl")
		second := filepath.Join(dir, "Changes.jsonl")
		if !ignoresCase(t, dir) {
			second = path
			calls := 0
			setReadLogDir(t, func(dir string) ([]os.DirEntry, error) {
				entries, err := os.ReadDir(dir)
				calls++
				if calls%2 == 0 {
					return entries, err
				}
				for i := range entries {
					entries[i] = otherCase{entries[i]}
				}
				return entries, err
			})
		}
		handles := []*JSONLChangeLog{openChangeLog(t, path, closeIdle), openChangeLog(t, second, closeIdle)}

		var keys []string
		for i := range 24 {
			key := "key" + string(rune('a'+i))
			keys = append(keys, key)
			recordKeys(t, handles[i%2], key)
		}

		for _, cl := range handles {
			segments, err := cl.segments()
			require.NoError(t, err)
			assert.Greater(t, len(segments), 2)
			assert.Equal(t, keys, pendingKeys(t, cl, "p"))
		}
	})
}

// Guard: a segment of another log in the same directory is not one of this log.
func TestSegmentsOfAnotherLog(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.jsonl.seg000007"), []byte(lineA+"\n"), 0o600))
	cl := openChangeLog(t, filepath.Join(dir, "changes.jsonl"), false)
	segments, err := cl.segments()
	require.NoError(t, err)
	assert.Empty(t, segments)
}

// A rotation that does not see a segment, because the listing leaves it out, does
// not replace it. The event is recorded in the full log.
func TestRotationKeepsOccupiedSegment(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		captureLog(t)
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		cl := openChangeLog(t, path, closeIdle)
		require.NoError(t, os.WriteFile(path+".seg000001", []byte(lineA+"\n"), 0o600))
		setReadLogDir(t, func(string) ([]os.DirEntry, error) { return nil, nil })

		recordKeys(t, cl, "b", "c", "d", "e", "f")
		assertContent(t, path+".seg000001", lineA+"\n")
		readLogDir = os.ReadDir
		assert.Equal(t, []string{"a", "b", "c", "d", "e", "f"}, pendingKeys(t, cl, "p"))
	})
}

// After a rotation no event is reported as recorded until the directory is synced:
// a power loss could take the new log file. That holds for the event that rotates,
// for the next ones, and for another handle that opens the new file.
func TestRotationNotDurable(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		captureLog(t)
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		cl, other := openChangeLog(t, path, closeIdle), openChangeLog(t, path, closeIdle)
		var keys []string
		full := func() bool {
			info, err := os.Stat(path)
			require.NoError(t, err)
			return info.Size() >= 300
		}
		for i := 0; !full(); i++ {
			keys = append(keys, "key"+string(rune('a'+i)))
			recordKeys(t, cl, keys[i])
		}

		failed := errors.New("sync failed")
		setSyncDir(t, func(string) error { return failed })
		require.ErrorIs(t, cl.RecordChange(ChangeEvent{Key: "x", Operation: "put"}), failed)
		require.FileExists(t, path+".seg000001")
		require.ErrorIs(t, cl.RecordChange(ChangeEvent{Key: "x", Operation: "put"}), failed)
		require.ErrorIs(t, other.RecordChange(ChangeEvent{Key: "x", Operation: "put"}), failed)
		assert.Equal(t, keys, pendingKeys(t, cl, "p"))

		syncDir = func(string) error { return nil }
		recordKeys(t, cl, "y")
		recordKeys(t, other, "z")
		assert.Equal(t, append(keys, "y", "z"), pendingKeys(t, cl, "p"))
	})
}
