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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rewriteFile replaces the content of the log with the given events.
func (cl *JSONLChangeLog) rewriteFile(events []ChangeEvent) error {
	var content []byte
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		content = append(append(content, data...), '\n')
	}
	return cl.replaceFile(content)
}

func TestNewJSONLChangeLog(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	require.NotNil(t, cl)
	defer cl.Close()

	assert.Equal(t, logPath, cl.filePath)
	assert.Equal(t, int64(1024*1024), cl.maxSize)
	assert.Equal(t, runtime.GOOS == "windows", cl.file == nil, "only Windows closes an idle file")
}

func TestNewJSONLChangeLog_InvalidPath(t *testing.T) {
	// Try to create log in non-existent directory without permissions
	_, err := NewJSONLChangeLog("/nonexistent/path/changes.jsonl", 1024)
	assert.Error(t, err)
}

func TestRecordChange(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	event := ChangeEvent{
		Key:       "test/file.txt",
		Operation: "put",
		ETag:      "etag123",
		Size:      1024,
	}

	err = cl.RecordChange(event)
	require.NoError(t, err)

	// Verify file was written
	info, err := os.Stat(logPath)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))
}

func TestRecordChange_SetsTimestamp(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	event := ChangeEvent{
		Key:       "test/file.txt",
		Operation: "put",
	}

	before := time.Now()
	err = cl.RecordChange(event)
	require.NoError(t, err)
	after := time.Now()

	// Retrieve and verify timestamp was set
	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	require.Len(t, events, 1)

	assert.True(t, events[0].Timestamp.After(before) || events[0].Timestamp.Equal(before))
	assert.True(t, events[0].Timestamp.Before(after) || events[0].Timestamp.Equal(after))
}

func TestRecordChange_InitializesProcessedMap(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	event := ChangeEvent{
		Key:       "test/file.txt",
		Operation: "put",
	}

	err = cl.RecordChange(event)
	require.NoError(t, err)

	// Verify Processed map was initialized
	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.NotNil(t, events[0].Processed)
}

func TestGetUnprocessed(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record multiple events
	events := []ChangeEvent{
		{Key: "file1.txt", Operation: "put", ETag: "etag1", Size: 100},
		{Key: "file2.txt", Operation: "put", ETag: "etag2", Size: 200},
		{Key: "file3.txt", Operation: "delete"},
	}

	for _, event := range events {
		err := cl.RecordChange(event)
		require.NoError(t, err)
	}

	// Get unprocessed for policy1
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 3)

	// Verify all events are returned
	keys := make(map[string]bool)
	for _, e := range unprocessed {
		keys[e.Key] = true
	}
	assert.True(t, keys["file1.txt"])
	assert.True(t, keys["file2.txt"])
	assert.True(t, keys["file3.txt"])
}

func TestGetUnprocessed_FiltersByPolicy(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record events and mark some as processed
	event1 := ChangeEvent{
		Key:       "file1.txt",
		Operation: "put",
	}
	err = cl.RecordChange(event1)
	require.NoError(t, err)

	// Mark as processed for policy1
	err = cl.MarkProcessed("file1.txt", "policy1")
	require.NoError(t, err)

	event2 := ChangeEvent{
		Key:       "file2.txt",
		Operation: "put",
	}
	err = cl.RecordChange(event2)
	require.NoError(t, err)

	// Get unprocessed for policy1 - should only return file2.txt
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 1)
	assert.Equal(t, "file2.txt", unprocessed[0].Key)

	// Get unprocessed for policy2 - should return both
	unprocessed, err = cl.GetUnprocessed("policy2")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 2)
}

func TestMarkProcessed(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record event
	event := ChangeEvent{
		Key:       "test.txt",
		Operation: "put",
	}
	err = cl.RecordChange(event)
	require.NoError(t, err)

	// Verify unprocessed
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 1)

	// Mark as processed
	err = cl.MarkProcessed("test.txt", "policy1")
	require.NoError(t, err)

	// Verify now processed
	unprocessed, err = cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 0)
}

func TestMarkProcessed_MultipleKeys(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record multiple events
	for i := 1; i <= 3; i++ {
		event := ChangeEvent{
			Key:       filepath.Join("test", fmt.Sprintf("file%d.txt", i)),
			Operation: "put",
		}
		err := cl.RecordChange(event)
		require.NoError(t, err)
	}

	// Mark one as processed
	err = cl.MarkProcessed("test/file2.txt", "policy1")
	require.NoError(t, err)

	// Verify correct filtering
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 2)

	keys := make(map[string]bool)
	for _, e := range unprocessed {
		keys[e.Key] = true
	}
	assert.True(t, keys["test/file1.txt"])
	assert.True(t, keys["test/file3.txt"])
	assert.False(t, keys["test/file2.txt"])
}

func TestRotate(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record event
	event := ChangeEvent{
		Key:       "test.txt",
		Operation: "put",
	}
	err = cl.RecordChange(event)
	require.NoError(t, err)

	// Rotate
	err = cl.Rotate()
	require.NoError(t, err)

	// Verify backup file exists
	files, err := os.ReadDir(tmpDir)
	require.NoError(t, err)

	foundBackup := false
	for _, file := range files {
		if isBackup(file.Name()) {
			foundBackup = true
			break
		}
	}
	assert.True(t, foundBackup, "backup file should exist")

	// Verify new file is empty or small
	info, err := os.Stat(logPath)
	require.NoError(t, err)
	assert.Equal(t, int64(0), info.Size())

	// Verify can still write to new file
	event2 := ChangeEvent{
		Key:       "test2.txt",
		Operation: "put",
	}
	err = cl.RecordChange(event2)
	require.NoError(t, err)
}

func TestRotate_AutomaticOnMaxSize(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	// Set very small max size to trigger rotation
	cl, err := NewJSONLChangeLog(logPath, 100)
	require.NoError(t, err)
	defer cl.Close()
	require.NoError(t, cl.SetPolicies([]string{"p"}))

	// Record events until rotation
	for i := 0; i < 10; i++ {
		event := ChangeEvent{
			Key:       filepath.Join("test", fmt.Sprintf("file%d.txt", i)),
			Operation: "put",
			ETag:      "etag-very-long-string-to-increase-size",
			Size:      1024,
		}
		err := cl.RecordChange(event)
		require.NoError(t, err)
		require.NoError(t, cl.MarkProcessed(event.Key, "p"))
	}

	// Check for backup files
	files, err := os.ReadDir(tmpDir)
	require.NoError(t, err)

	backupCount := 0
	for _, file := range files {
		if isBackup(file.Name()) {
			backupCount++
		}
	}

	// Should have at least one backup due to rotation
	assert.Greater(t, backupCount, 0, "should have created backup files")
}

// pendingKeys returns the keys that the policy has not processed.
func pendingKeys(t *testing.T, cl *JSONLChangeLog, policyID string) []string {
	t.Helper()
	events, err := cl.GetUnprocessed(policyID)
	require.NoError(t, err)
	var keys []string
	for _, event := range events {
		keys = append(keys, event.Key)
	}
	return keys
}

// A log that has reached its size stays in place until each policy that was named
// has processed all its events, also when the log was opened again since.
func TestRotationWaitsForEachPolicy(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		open := func() *JSONLChangeLog {
			cl, err := newJSONLChangeLog(path, 1, closeIdle)
			require.NoError(t, err)
			t.Cleanup(func() { _ = cl.Close() })
			return cl
		}
		cl := open()
		require.NoError(t, cl.SetPolicies([]string{"p", "q", "p"}))
		assertContent(t, path+".policy", `["p","q"]`+"\n")
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
		assert.Equal(t, []string{"a", "b"}, pendingKeys(t, cl, "p"))
		assert.Equal(t, []string{"a", "b"}, pendingKeys(t, cl, "q"))

		require.NoError(t, cl.MarkProcessed("a", "p"))
		require.NoError(t, cl.MarkProcessed("b", "p"))
		cl = open()
		require.NoError(t, cl.MarkProcessed("a", "q"))
		assert.Empty(t, backupsOf(t, path))
		assert.Equal(t, []string{"b"}, pendingKeys(t, cl, "q"))

		require.NoError(t, cl.MarkProcessed("b", "q"))
		assert.Len(t, backupsOf(t, path), 1)
		assertContent(t, path, "")

		// The new log says nothing about q, which has not read it yet.
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "c", Operation: "put"}))
		require.NoError(t, cl.MarkProcessed("c", "p"))
		assert.Len(t, backupsOf(t, path), 1)
		assert.Equal(t, []string{"c"}, pendingKeys(t, cl, "q"))
	})
}

// A policy that is no longer named does not hold up the rotation. Its sync that is
// still running does not bring it back.
func TestRotationWithoutRemovedPolicy(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n"+lineB+"\n", 1)
	require.NoError(t, cl.SetPolicies([]string{"old", "p"}))
	event := pendingOf(t, cl, "a")
	require.NoError(t, cl.MarkProcessed("a", "p"))
	require.NoError(t, cl.MarkProcessed("b", "p"))
	assert.Empty(t, backupsOf(t, path))

	require.NoError(t, cl.SetPolicies([]string{"p"}))
	require.NoError(t, cl.acknowledge(t.Context(), event, "old"))
	assertContent(t, path+".policy", `["p"]`+"\n")
	assert.Empty(t, backupsOf(t, path), "old has not processed b")
	require.NoError(t, cl.MarkProcessed("b", "p"))
	assert.Len(t, backupsOf(t, path), 1)
}

// A read alone does not hold up the rotation: a poll under a new id adds nothing
// to the policies that the rotation waits for.
func TestReadHoldsNoRotation(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1)
	require.NoError(t, os.WriteFile(path+".policy", []byte(`["p"]`), 0o600))
	assert.Equal(t, []string{"a"}, pendingKeys(t, cl, "poll"))
	assertContent(t, path+".policy", `["p"]`)
	require.NoError(t, cl.MarkProcessed("a", "p"))
	assert.Len(t, backupsOf(t, path), 1)
}

// A list with an id that the log could not read back is refused as a whole.
func TestSetPoliciesInvalid(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1)
	_, err := cl.GetUnprocessed("\xff")
	require.ErrorIs(t, err, errPolicyIDInvalid)
	require.ErrorIs(t, cl.MarkProcessed("a", "\xff"), errPolicyIDInvalid)
	require.ErrorIs(t, cl.SetPolicies([]string{"p", "\xff"}), errPolicyIDInvalid)
	assert.NoFileExists(t, path+".policy")
	assertNoTempFile(t, path)

	require.NoError(t, cl.Close())
	require.ErrorIs(t, cl.SetPolicies([]string{"p"}), ErrChangeLogClosed)
}

// An event stays marked when the rotation after it fails, and the next mark
// tries the rotation again.
func TestRotationFailsAfterMark(t *testing.T) {
	logged := captureLog(t)
	cl, path := openLogWith(t, lineA+"\n", 1)
	require.NoError(t, cl.SetPolicies([]string{"p"}))
	setRename(t, func(oldPath, newPath string) error {
		if newPath != path {
			return errors.New("no rename")
		}
		return os.Rename(oldPath, newPath)
	})
	require.NoError(t, cl.MarkProcessed("a", "p"))
	assert.Contains(t, logged.String(), "not rotated")
	assert.Empty(t, pendingKeys(t, cl, "p"))

	setRename(t, os.Rename)
	require.NoError(t, cl.MarkProcessed("a", "p"))
	assert.Len(t, backupsOf(t, path), 1)
}

func TestConcurrency(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	const numGoroutines = 100
	const eventsPerGoroutine = 10

	var wg sync.WaitGroup
	wg.Add(numGoroutines)

	// Concurrent writes
	for i := 0; i < numGoroutines; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < eventsPerGoroutine; j++ {
				event := ChangeEvent{
					Key:       filepath.Join(fmt.Sprintf("goroutine%d", id), fmt.Sprintf("file%d.txt", j)),
					Operation: "put",
					Size:      int64(id * j),
				}
				err := cl.RecordChange(event)
				assert.NoError(t, err)
			}
		}(i)
	}

	wg.Wait()

	// Verify all events were recorded
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Equal(t, numGoroutines*eventsPerGoroutine, len(unprocessed))
}

func TestConcurrency_ReadWrite(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	const numWriters = 50
	const numReaders = 50
	const eventsPerWriter = 5

	var wg sync.WaitGroup
	wg.Add(numWriters + numReaders)

	// Concurrent writers
	for i := 0; i < numWriters; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < eventsPerWriter; j++ {
				event := ChangeEvent{
					Key:       filepath.Join(fmt.Sprintf("writer%d", id), fmt.Sprintf("file%d.txt", j)),
					Operation: "put",
				}
				_ = cl.RecordChange(event)
			}
		}(i)
	}

	// Concurrent readers
	for i := 0; i < numReaders; i++ {
		go func(id int) {
			defer wg.Done()
			_, _ = cl.GetUnprocessed(fmt.Sprintf("policy%d", id))
		}(i)
	}

	wg.Wait()
}

func TestLargeChangelog(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping large changelog test in short mode")
	}

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 10*1024*1024) // 10MB
	require.NoError(t, err)
	defer cl.Close()

	const numEvents = 1000

	// Record many events
	for i := 0; i < numEvents; i++ {
		event := ChangeEvent{
			Key:       filepath.Join("large", fmt.Sprintf("file%05d.txt", i)),
			Operation: "put",
			ETag:      fmt.Sprintf("etag-%05d", i),
			Size:      int64(i * 100),
		}
		err := cl.RecordChange(event)
		require.NoError(t, err)
	}

	// Verify all can be retrieved
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Equal(t, numEvents, len(unprocessed))

	// Mark half as processed
	for i := 0; i < numEvents/2; i++ {
		key := filepath.Join("large", fmt.Sprintf("file%05d.txt", i))
		err := cl.MarkProcessed(key, "policy1")
		require.NoError(t, err)
	}

	// Verify correct count
	unprocessed, err = cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Equal(t, numEvents/2, len(unprocessed))
}

func TestMultiplePolicies(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record events
	events := []ChangeEvent{
		{Key: "file1.txt", Operation: "put"},
		{Key: "file2.txt", Operation: "put"},
		{Key: "file3.txt", Operation: "delete"},
	}

	for _, event := range events {
		err := cl.RecordChange(event)
		require.NoError(t, err)
	}

	// Mark different events as processed for different policies
	err = cl.MarkProcessed("file1.txt", "policy1")
	require.NoError(t, err)

	err = cl.MarkProcessed("file2.txt", "policy2")
	require.NoError(t, err)

	err = cl.MarkProcessed("file3.txt", "policy1")
	require.NoError(t, err)

	// Verify policy1 sees only file2.txt as unprocessed
	unprocessed1, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed1, 1)
	assert.Equal(t, "file2.txt", unprocessed1[0].Key)

	// Verify policy2 sees file1.txt and file3.txt as unprocessed
	unprocessed2, err := cl.GetUnprocessed("policy2")
	require.NoError(t, err)
	assert.Len(t, unprocessed2, 2)

	keys := make(map[string]bool)
	for _, e := range unprocessed2 {
		keys[e.Key] = true
	}
	assert.True(t, keys["file1.txt"])
	assert.True(t, keys["file3.txt"])
}

func TestClose(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	err = cl.Close()
	require.NoError(t, err)

	// Verify file is closed (operations should fail)
	event := ChangeEvent{
		Key:       "test.txt",
		Operation: "put",
	}
	err = cl.RecordChange(event)
	assert.Error(t, err)
}

func TestClose_MultipleCloses(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)

	// First close should succeed
	err = cl.Close()
	require.NoError(t, err)

	// Second close should not panic
	err = cl.Close()
	// Error is acceptable since file is already closed
	_ = err
}

func TestChangeEvent_JSONSerialization(t *testing.T) {
	event := ChangeEvent{
		Key:       "test/file.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag123",
		Size:      1024,
		Processed: map[string]bool{
			"policy1": true,
			"policy2": false,
		},
	}

	// Marshal and unmarshal
	data, err := json.Marshal(event)
	require.NoError(t, err)

	var decoded ChangeEvent
	err = json.Unmarshal(data, &decoded)
	require.NoError(t, err)

	assert.Equal(t, event.Key, decoded.Key)
	assert.Equal(t, event.Operation, decoded.Operation)
	assert.Equal(t, event.ETag, decoded.ETag)
	assert.Equal(t, event.Size, decoded.Size)
	assert.Equal(t, event.Processed["policy1"], decoded.Processed["policy1"])
	assert.Equal(t, event.Processed["policy2"], decoded.Processed["policy2"])
}

func TestGetUnprocessed_EmptyLog(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Empty(t, unprocessed)
}

func TestMarkProcessed_NonexistentKey(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "changes.jsonl")

	cl, err := NewJSONLChangeLog(logPath, 1024*1024)
	require.NoError(t, err)
	defer cl.Close()

	// Record one event
	event := ChangeEvent{
		Key:       "exists.txt",
		Operation: "put",
	}
	err = cl.RecordChange(event)
	require.NoError(t, err)

	// Mark non-existent key - should not error
	err = cl.MarkProcessed("nonexistent.txt", "policy1")
	require.NoError(t, err)

	// Verify original event is still unprocessed
	unprocessed, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 1)
	assert.Equal(t, "exists.txt", unprocessed[0].Key)
}
