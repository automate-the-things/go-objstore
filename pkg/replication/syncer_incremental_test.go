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
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockChangeLog implements ChangeLog for testing incremental sync
type mockChangeLog struct {
	events    []ChangeEvent
	processed map[string]map[string]bool // key -> policyID -> processed
}

func newMockChangeLog() *mockChangeLog {
	return &mockChangeLog{
		events:    make([]ChangeEvent, 0),
		processed: make(map[string]map[string]bool),
	}
}

func (m *mockChangeLog) RecordChange(event ChangeEvent) error {
	m.events = append(m.events, event)
	return nil
}

func (m *mockChangeLog) GetUnprocessed(policyID string) ([]ChangeEvent, error) {
	var unprocessed []ChangeEvent
	for _, event := range m.events {
		if m.processed[event.Key] == nil || !m.processed[event.Key][policyID] {
			unprocessed = append(unprocessed, event)
		}
	}
	return unprocessed, nil
}

func (m *mockChangeLog) MarkProcessed(key, policyID string) error {
	if m.processed[key] == nil {
		m.processed[key] = make(map[string]bool)
	}
	m.processed[key][policyID] = true
	return nil
}

func (m *mockChangeLog) Rotate() error {
	return nil
}

func (m *mockChangeLog) Close() error {
	return nil
}

func TestSyncIncremental_Success(t *testing.T) {
	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	// Add objects to source
	testData1 := []byte("test data 1")
	testData2 := []byte("test data 2")
	source.data["file1.txt"] = testData1
	source.data["file2.txt"] = testData2
	source.objects["file1.txt"] = &common.Metadata{Size: int64(len(testData1)), ETag: "etag1"}
	source.objects["file2.txt"] = &common.Metadata{Size: int64(len(testData2)), ETag: "etag2"}

	// Create change log with put events
	changeLog := newMockChangeLog()
	changeLog.RecordChange(ChangeEvent{
		Key:       "file1.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag1",
		Size:      int64(len(testData1)),
	})
	changeLog.RecordChange(ChangeEvent{
		Key:       "file2.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag2",
		Size:      int64(len(testData2)),
	})

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Run incremental sync
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Verify results
	assert.Equal(t, 2, result.Synced)
	assert.Equal(t, 0, result.Failed)
	assert.Equal(t, 0, result.Deleted)

	// Verify data was synced
	assert.Contains(t, dest.data, "file1.txt")
	assert.Contains(t, dest.data, "file2.txt")
	assert.Equal(t, testData1, dest.data["file1.txt"])
	assert.Equal(t, testData2, dest.data["file2.txt"])

	// Verify events were marked as processed
	unprocessed, err := changeLog.GetUnprocessed("test-policy")
	require.NoError(t, err)
	assert.Empty(t, unprocessed)
}

func TestSyncIncremental_DeleteEvents(t *testing.T) {
	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	// Add object to destination (to be deleted)
	testData := []byte("test data")
	dest.data["file1.txt"] = testData
	dest.objects["file1.txt"] = &common.Metadata{Size: int64(len(testData)), ETag: "etag1"}

	// Create change log with delete event
	changeLog := newMockChangeLog()
	changeLog.RecordChange(ChangeEvent{
		Key:       "file1.txt",
		Operation: "delete",
		Timestamp: time.Now(),
	})

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Run incremental sync
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Verify results
	assert.Equal(t, 0, result.Synced)
	assert.Equal(t, 1, result.Deleted)
	assert.Equal(t, 0, result.Failed)

	// Verify object was deleted (extendedMockStorage handles delete internally)
	assert.NotContains(t, dest.data, "file1.txt")

	// Verify event was marked as processed
	unprocessed, err := changeLog.GetUnprocessed("test-policy")
	require.NoError(t, err)
	assert.Empty(t, unprocessed)
}

func TestSyncIncremental_MixedEvents(t *testing.T) {
	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	// Setup source data
	testData1 := []byte("test data 1")
	testData2 := []byte("test data 2")
	source.data["file1.txt"] = testData1
	source.data["file2.txt"] = testData2
	source.objects["file1.txt"] = &common.Metadata{Size: int64(len(testData1)), ETag: "etag1"}
	source.objects["file2.txt"] = &common.Metadata{Size: int64(len(testData2)), ETag: "etag2"}

	// Setup destination with file to delete
	testData3 := []byte("old data")
	dest.data["file3.txt"] = testData3
	dest.objects["file3.txt"] = &common.Metadata{Size: int64(len(testData3)), ETag: "etag3"}

	// Create change log with mixed events
	changeLog := newMockChangeLog()
	changeLog.RecordChange(ChangeEvent{
		Key:       "file1.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag1",
		Size:      int64(len(testData1)),
	})
	changeLog.RecordChange(ChangeEvent{
		Key:       "file2.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag2",
		Size:      int64(len(testData2)),
	})
	changeLog.RecordChange(ChangeEvent{
		Key:       "file3.txt",
		Operation: "delete",
		Timestamp: time.Now(),
	})

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Run incremental sync
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Verify results
	assert.Equal(t, 2, result.Synced)
	assert.Equal(t, 1, result.Deleted)
	assert.Equal(t, 0, result.Failed)

	// Verify puts worked
	assert.Contains(t, dest.data, "file1.txt")
	assert.Contains(t, dest.data, "file2.txt")

	// Verify delete worked
	assert.NotContains(t, dest.data, "file3.txt")
}

func TestSyncIncremental_PartialFailure(t *testing.T) {
	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	// Add one object to source
	testData1 := []byte("test data 1")
	source.data["file1.txt"] = testData1
	source.objects["file1.txt"] = &common.Metadata{Size: int64(len(testData1)), ETag: "etag1"}

	// file2.txt doesn't exist in source - will cause error

	// Create change log
	changeLog := newMockChangeLog()
	changeLog.RecordChange(ChangeEvent{
		Key:       "file1.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag1",
		Size:      int64(len(testData1)),
	})
	changeLog.RecordChange(ChangeEvent{
		Key:       "file2.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag2",
		Size:      100,
	})

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Run incremental sync
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Verify results - one success, one failure
	assert.Equal(t, 1, result.Synced)
	assert.Equal(t, 1, result.Failed)
	assert.Len(t, result.Errors, 1)

	// Verify successful file was synced
	assert.Contains(t, dest.data, "file1.txt")

	// Verify only successful event was marked as processed
	unprocessed, err := changeLog.GetUnprocessed("test-policy")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 1)
	assert.Equal(t, "file2.txt", unprocessed[0].Key)
}

func TestSyncIncremental_EmptyChangeLog(t *testing.T) {
	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	// Create empty change log
	changeLog := newMockChangeLog()

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Run incremental sync
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Verify no operations
	assert.Equal(t, 0, result.Synced)
	assert.Equal(t, 0, result.Deleted)
	assert.Equal(t, 0, result.Failed)
}

func TestSyncIncremental_AlreadyProcessed(t *testing.T) {
	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	testData := []byte("test data")
	source.data["file1.txt"] = testData
	source.objects["file1.txt"] = &common.Metadata{Size: int64(len(testData)), ETag: "etag1"}

	// Create change log with already processed event
	changeLog := newMockChangeLog()
	changeLog.RecordChange(ChangeEvent{
		Key:       "file1.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag1",
		Size:      int64(len(testData)),
	})

	// Mark as processed
	changeLog.MarkProcessed("file1.txt", "test-policy")

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Run incremental sync
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Verify nothing was synced
	assert.Equal(t, 0, result.Synced)
	assert.Equal(t, 0, result.Deleted)
	assert.Equal(t, 0, result.Failed)
}

func TestSyncIncremental_MultiplePolicies(t *testing.T) {
	source := newExtendedMockStorage()
	dest1 := newExtendedMockStorage()
	dest2 := newExtendedMockStorage()

	testData := []byte("test data")
	source.data["file1.txt"] = testData
	source.objects["file1.txt"] = &common.Metadata{Size: int64(len(testData)), ETag: "etag1"}

	// Create change log with one event
	changeLog := newMockChangeLog()
	changeLog.RecordChange(ChangeEvent{
		Key:       "file1.txt",
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      "etag1",
		Size:      int64(len(testData)),
	})

	// Create first syncer (policy1)
	policy1 := common.ReplicationPolicy{
		ID:                 "policy1",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer1 := &Syncer{
		policy:   policy1,
		source:   source,
		dest:     dest1,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// First sync
	result1, err := syncer1.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.Equal(t, 1, result1.Synced)

	// Verify event is processed for policy1 but not policy2
	unprocessed1, err := changeLog.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Empty(t, unprocessed1)

	unprocessed2, err := changeLog.GetUnprocessed("policy2")
	require.NoError(t, err)
	assert.Len(t, unprocessed2, 1)

	// Create second syncer (policy2)
	policy2 := common.ReplicationPolicy{
		ID:                 "policy2",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer2 := &Syncer{
		policy:   policy2,
		source:   source,
		dest:     dest2,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Second sync
	result2, err := syncer2.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.Equal(t, 1, result2.Synced)

	// Now both should have empty unprocessed
	unprocessed2, err = changeLog.GetUnprocessed("policy2")
	require.NoError(t, err)
	assert.Empty(t, unprocessed2)
}

func TestSyncIncremental_UnknownOperation(t *testing.T) {
	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	// Create change log with unknown operation
	changeLog := newMockChangeLog()
	changeLog.RecordChange(ChangeEvent{
		Key:       "file1.txt",
		Operation: "unknown",
		Timestamp: time.Now(),
	})

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// The sync cannot apply the event, so it counts as failed
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	assert.Equal(t, 0, result.Synced)
	assert.Equal(t, 0, result.Deleted)
	assert.Equal(t, 1, result.Failed)

	// Event should still be unprocessed
	unprocessed, err := changeLog.GetUnprocessed("test-policy")
	require.NoError(t, err)
	assert.Len(t, unprocessed, 1)
}

func TestSyncIncremental_LargeChangeLog(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping large changelog test in short mode")
	}

	source := newExtendedMockStorage()
	dest := newExtendedMockStorage()

	// Create many events
	const numEvents = 100
	changeLog := newMockChangeLog()

	for i := 0; i < numEvents; i++ {
		key := fmt.Sprintf("file%d.txt", i)
		testData := []byte(fmt.Sprintf("test data %d", i))

		source.data[key] = testData
		source.objects[key] = &common.Metadata{
			Size: int64(len(testData)),
			ETag: fmt.Sprintf("etag%d", i),
		}

		changeLog.RecordChange(ChangeEvent{
			Key:       key,
			Operation: "put",
			Timestamp: time.Now(),
			ETag:      fmt.Sprintf("etag%d", i),
			Size:      int64(len(testData)),
		})
	}

	// Create syncer
	policy := common.ReplicationPolicy{
		ID:                 "test-policy",
		SourceBackend:      "mock",
		DestinationBackend: "mock",
		ReplicationMode:    common.ReplicationModeTransparent,
	}

	syncer := &Syncer{
		policy:   policy,
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	// Run incremental sync
	result, err := syncer.SyncIncremental(context.Background(), changeLog)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Verify all synced
	assert.Equal(t, numEvents, result.Synced)
	assert.Equal(t, 0, result.Failed)

	// Verify all in destination
	assert.Len(t, dest.data, numEvents)

	// Verify all processed
	unprocessed, err := changeLog.GetUnprocessed("test-policy")
	require.NoError(t, err)
	assert.Empty(t, unprocessed)
}

// scopedSync is a syncer for a policy with a source prefix. Its destination has the
// object old under both prefixes of the tests.
func scopedSync(id, prefix string) changeLogSync {
	sync := newChangeLogSync()
	sync.policy.ID, sync.policy.SourcePrefix = id, prefix
	for _, key := range []string{"important-data/new", "logs/new"} {
		sync.store(key, "content")
	}
	for _, key := range []string{"important-data/old", "logs/old"} {
		sync.to.data[key] = []byte("content")
	}
	return sync
}

func keysOf(storage *extendedMockStorage) []string {
	return slices.Sorted(maps.Keys(storage.data))
}

// Two policies with separate prefixes share a log. Each one applies only the puts and
// the deletes under its prefix, and settles the others, so the full log is rotated.
func TestSyncIncrementalSourcePrefix(t *testing.T) {
	record := func(t *testing.T, cl ChangeLog) {
		t.Helper()
		for _, prefix := range []string{"important-data/", "logs/"} {
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: prefix + "new", Operation: "put"}))
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: prefix + "old", Operation: "delete"}))
		}
	}
	check := func(t *testing.T, cl ChangeLog) {
		t.Helper()
		data, logs := scopedSync("data", "important-data/"), scopedSync("logs", "logs/")
		for _, sync := range []changeLogSync{data, logs} {
			result := sync.run(t, cl)
			assert.Equal(t, 1, result.Synced)
			assert.Equal(t, 1, result.Deleted)
			assert.Zero(t, result.Failed)
			assert.Empty(t, result.Errors)
			assert.Equal(t, int64(len("content")), result.BytesTotal)

			pending, err := cl.GetUnprocessed(sync.policy.ID)
			require.NoError(t, err)
			assert.Empty(t, pending)
		}
		assert.Equal(t, []string{"important-data/new", "logs/old"}, keysOf(data.to))
		assert.Equal(t, []string{"important-data/old", "logs/new"}, keysOf(logs.to))
	}

	t.Run("JSONL change log", func(t *testing.T) {
		cl, path := openLogWith(t, "", 1)
		require.NoError(t, cl.SetPolicies([]string{"data", "logs"}))
		record(t, cl)
		check(t, cl)
		assert.Len(t, backupsOf(t, path), 1)
		assertContent(t, path, "")
	})
	t.Run("another change log", func(t *testing.T) {
		cl := newMockChangeLog()
		record(t, cl)
		check(t, cl)
	})
}

// A change outside the prefix that cannot be settled is named in the result and stays
// pending. No counter includes it.
func TestSyncIncrementalSourcePrefixNotSettled(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "logs/old", Operation: "delete"}))
	sync := scopedSync("p", "important-data/")
	setRename(t, func(_, _ string) error { return errors.New("disk is gone") })

	result := sync.run(t, cl)
	assert.Zero(t, result.Synced+result.Deleted+result.Failed)
	require.Len(t, result.Errors, 1)
	assert.Contains(t, result.Errors[0], "logs/old: outside the source prefix but not marked as processed: ")
	assert.Contains(t, result.Errors[0], "disk is gone")
	assert.Equal(t, []string{"delete"}, pendingOperations(t, cl))
	assert.Contains(t, sync.to.data, "logs/old")
}

// The incremental sync covers the keys that the full sync covers. The local backend
// lists the cleaned path of a key and records the key as it was spelled. An object
// store lists each key as it is.
func TestSyncIncrementalSourcePrefixAsListed(t *testing.T) {
	for _, test := range []struct {
		backend, prefix, key string
		covered              bool
	}{
		{"local", "", "a/b", true},
		{"local", "a/", "a/b", true},
		{"local", "a", "ab", true},
		{"local", "a/", "ab", false},
		{"local", "a/", "A/b", false},
		{"local", "a/", "./a/b", true},
		{"local", "a/b", "a/./b", true},
		{"local", "./a/", "./a/b", false},
		{"s3", "", "a/b", true},
		{"s3", "a/", "a/b", true},
		{"s3", "a/", "ab", false},
		{"s3", "a/", "./a/b", false},
		{"s3", "./a/", "./a/b", true},
	} {
		t.Run(test.backend+" "+test.prefix+" "+test.key, func(t *testing.T) {
			sync := newChangeLogSync()
			sync.policy.SourceBackend, sync.policy.SourcePrefix = test.backend, test.prefix
			if test.backend == "local" {
				source := local.New()
				require.NoError(t, source.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
				require.NoError(t, source.Put(test.key, strings.NewReader("content")))
				listed, err := source.ListWithOptions(t.Context(), &common.ListOptions{Prefix: test.prefix})
				require.NoError(t, err)
				assert.Equal(t, test.covered, len(listed.Objects) == 1, "the full sync")
			}
			sync.to.data[sync.spelledName(test.key)] = []byte("content")
			cl, _ := openLogWith(t, "", 1<<20)
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: test.key, Operation: "delete"}))

			assert.Equal(t, test.covered, sync.run(t, cl).Deleted == 1)
			assert.Equal(t, !test.covered, len(sync.to.data) == 1)
			assert.Empty(t, pendingOperations(t, cl))
		})
	}
}

// A prefix that the local backend refuses to list fails the incremental sync with the
// error of the full sync. The changes stay pending, so a corrected prefix applies them.
func TestSyncIncrementalRefusedSourcePrefix(t *testing.T) {
	for name, prefix := range map[string]string{
		"absolute":        "/reports/",
		"parent":          "../reports/",
		"policy file":     common.LifecyclePolicyFile,
		"own policy file": "own-policies.json",
	} {
		t.Run(name, func(t *testing.T) {
			sync := newChangeLogSync()
			source := local.New()
			require.NoError(t, source.Configure(map[string]string{
				"path":                 t.TempDir(),
				"lifecycleManagerType": "persistent",
				"lifecyclePolicyFile":  "own-policies.json",
			}, common.Credentials{}))
			sync.source = source
			sync.policy.SourceBackend, sync.policy.SourcePrefix = "local", prefix
			sync.to.data["reports/old"] = []byte("content")
			cl, path := openLogWith(t, "", 1<<20)
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: "reports/old", Operation: "delete"}))
			before, err := os.ReadFile(path)
			require.NoError(t, err)

			_, full := sync.SyncAll(t.Context())
			require.Error(t, full)
			result, err := sync.SyncIncremental(t.Context(), cl)
			require.EqualError(t, err, full.Error())
			assert.Nil(t, result)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after))
			assert.Equal(t, []string{"delete"}, pendingOperations(t, cl))

			sync.policy.SourcePrefix = "reports/"
			assert.Equal(t, 1, sync.run(t, cl).Deleted)
			assert.Empty(t, sync.to.data)
		})
	}
}

// The local backend records a key as the caller has spelled it. A put and a delete reach
// the object that the full sync has copied, under the name that the source lists.
func TestSyncIncrementalUsesListedName(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	source, ok := local.New().(*local.Local)
	require.True(t, ok)
	require.NoError(t, source.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	dest := memory.New()
	sync := newChangeLogSync()
	sync.source, sync.dest, sync.policy.SourceBackend = source, dest, "local"
	content := func(key string) string {
		reader, err := dest.Get(key)
		require.NoError(t, err)
		data, err := io.ReadAll(reader)
		require.NoError(t, errors.Join(err, reader.Close()))
		return string(data)
	}

	require.NoError(t, source.Put("reports/x", strings.NewReader("first")))
	_, err := sync.SyncAll(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "first", content("reports/x"))

	source.SetChangeLog(&localChanges{JSONLChangeLog: cl})
	require.NoError(t, source.Put("reports/./x", strings.NewReader("second")))
	assert.Equal(t, 1, sync.run(t, cl).Synced)
	assert.Equal(t, "second", content("reports/x"))

	require.NoError(t, source.Delete("./reports/x"))
	assert.Equal(t, []string{"./reports/x"}, unprocessedKeys(t, cl))
	assert.Equal(t, 1, sync.run(t, cl).Deleted)
	keys, err := dest.List("")
	require.NoError(t, err)
	assert.Empty(t, keys)
	assert.Empty(t, unprocessedKeys(t, cl))
}

// A failed delete that ran again after a later put of the same object would remove the
// new replica. So the put settles it, also when the two spell the key differently. When
// that fails, both stay pending, and the next sync applies them in their order.
func TestSyncIncrementalSettlesOtherSpelling(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "./a", Operation: "delete"}))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
	sync := newChangeLogSync()
	sync.policy.SourceBackend = "local"
	sync.store("a", "content")
	sync.dest = noDelete{sync.to}

	setRename(t, func(_, _ string) error { return errors.New("disk is gone") })
	result := sync.run(t, cl)
	assert.Equal(t, 1, result.Synced)
	assert.Equal(t, 1, result.Failed)
	require.Len(t, result.Errors, 3)
	assert.Contains(t, result.Errors[1], "./a: replaced by a later change but not marked as processed: ")
	assert.Contains(t, result.Errors[2], "a: applied but not marked as processed: "+errEarlierChangePending.Error())
	assert.Equal(t, []string{"delete", "put"}, pendingOperations(t, cl))

	setRename(t, os.Rename)
	result = sync.run(t, cl)
	assert.Equal(t, 1, result.Synced)
	assert.Equal(t, 1, result.Failed)
	assert.Empty(t, pendingOperations(t, cl))
	assert.Equal(t, []string{"a"}, keysOf(sync.to))
}

// localChanges hands the changes of a local backend to a change log. While failing is
// set, it records nothing and keeps the keys.
type localChanges struct {
	*JSONLChangeLog
	failing bool
	missed  []string
}

// errLogFailed is the error of a localChanges that is failing.
var errLogFailed = errors.New("disk is full")

func (c *localChanges) RecordChange(event local.ChangeEvent) error {
	if c.failing {
		c.missed = append(c.missed, event.Key)
		return errLogFailed
	}
	return c.JSONLChangeLog.RecordChange(ChangeEvent{Key: event.Key, Operation: event.Operation})
}

// The guide describes this: the local backend returns the error of the change log for a
// change that it cannot record, although the object is stored or deleted. The incremental
// sync does not see that change. A full sync copies an object that the destination lacks.
// A missed delete is applied when it is recorded again.
func TestSyncIncrementalAfterMissedRecord(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	changes := &localChanges{JSONLChangeLog: cl}
	source, ok := local.New().(*local.Local)
	require.True(t, ok)
	require.NoError(t, source.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	source.SetChangeLog(changes)
	sync := newChangeLogSync()
	sync.source, sync.policy.SourceBackend = source, "local"

	require.NoError(t, source.Put("old", strings.NewReader("content")))
	assert.Equal(t, 1, sync.run(t, cl).Synced)

	changes.failing = true
	require.ErrorIs(t, source.Put("new", strings.NewReader("content")), errLogFailed)
	require.ErrorIs(t, source.Delete("old"), errLogFailed)
	assert.Equal(t, []string{"new", "old"}, changes.missed)
	stored, err := source.List("")
	require.NoError(t, err)
	assert.Equal(t, []string{"new"}, stored)
	result := sync.run(t, cl)
	assert.Zero(t, result.Synced+result.Deleted+result.Failed)
	assert.Equal(t, []string{"old"}, keysOf(sync.to))

	result, err = sync.SyncAll(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, result.Synced)
	assert.Equal(t, []string{"new", "old"}, keysOf(sync.to))

	changes.failing = false
	require.NoError(t, changes.RecordChange(local.ChangeEvent{Key: "old", Operation: "delete"}))
	assert.Equal(t, 1, sync.run(t, cl).Deleted)
	assert.Equal(t, []string{"new"}, keysOf(sync.to))
}

// recordAllKeys is step 3 of the guide for changes that were lost with their keys. The
// policy is the only writer of its destination, so each delete is allowed. The keys of
// the pending changes are compared under the name that the source lists.
func recordAllKeys(t *testing.T, cl *JSONLChangeLog, sync changeLogSync, source common.Storage, listed func(key string) string) {
	t.Helper()
	list := func(storage common.Storage) (keys []string) {
		page, err := storage.ListWithOptions(t.Context(), &common.ListOptions{})
		require.NoError(t, err)
		require.Empty(t, page.NextToken)
		for _, object := range page.Objects {
			keys = append(keys, object.Key)
		}
		return keys
	}
	atSource, elsewhere := list(source), list(sync.to)
	for _, key := range unprocessedKeys(t, cl) {
		elsewhere = append(elsewhere, listed(key))
	}
	for _, key := range atSource {
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: key, Operation: "put"}))
	}
	for _, key := range elsewhere {
		if !slices.Contains(atSource, key) {
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: key, Operation: "delete"}))
		}
	}
}

// The local backend records a key as it was spelled and lists its cleaned path, and the
// sync applies the change to that path. So the recovery of lost keys compares the
// cleaned path too: a delete for the other spelling would remove the live replica.
func TestSyncIncrementalAfterLostKeysLocal(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	source, ok := local.New().(*local.Local)
	require.True(t, ok)
	require.NoError(t, source.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	source.SetChangeLog(&localChanges{JSONLChangeLog: cl})
	sync := newChangeLogSync()
	sync.source, sync.policy.SourceBackend = source, "local"

	require.NoError(t, source.Put("./reports/x", strings.NewReader("content")))
	require.NoError(t, source.Put("./reports/gone", strings.NewReader("content")))
	require.NoError(t, source.Delete("reports/gone"))
	sync.to.data["reports/gone"] = []byte("content")
	assert.Equal(t, []string{"./reports/x", "./reports/gone", "reports/gone"}, unprocessedKeys(t, cl))

	recordAllKeys(t, cl, sync, source, func(key string) string {
		require.NoError(t, common.ValidateKey(key))
		return strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(key)), "/")
	})
	sync.run(t, cl) // the old put of the deleted object fails
	result := sync.run(t, cl)
	assert.Zero(t, result.Failed)
	assert.Empty(t, result.Errors)
	assert.Empty(t, unprocessedKeys(t, cl))
	assert.Equal(t, []string{"reports/x"}, keysOf(sync.to))
}

// The guide gives this procedure for changes that were lost with their keys. A full sync
// skips a copy that has the size, the ETag and the time of the new object. A put for each
// key of the source replaces it, and a delete removes what only the destination has. A
// delete also settles a pending put whose object is gone.
func TestSyncIncrementalAfterLostKeys(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	sync := newChangeLogSync()
	written := time.Now()
	for _, copied := range []struct {
		storage      *extendedMockStorage
		key, content string
	}{{sync.from, "same", "new"}, {sync.to, "same", "old"}, {sync.to, "deleted", "old"}} {
		copied.storage.data[copied.key] = []byte(copied.content)
		copied.storage.objects[copied.key] = &common.Metadata{Size: 3, ETag: "1-3", LastModified: written}
	}

	result, err := sync.SyncAll(t.Context())
	require.NoError(t, err)
	assert.Zero(t, result.Synced)
	assert.Equal(t, "old", string(sync.to.data["same"]))

	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "gone", Operation: "put"}))
	assert.Equal(t, 1, sync.run(t, cl).Failed)

	recordAllKeys(t, cl, sync, sync.from, func(key string) string { return key })
	sync.run(t, cl) // the old put of the missing object fails once more
	result = sync.run(t, cl)
	assert.Empty(t, result.Errors)
	assert.Empty(t, unprocessedKeys(t, cl))
	assert.Equal(t, []string{"same"}, keysOf(sync.to))
	assert.Equal(t, "new", string(sync.to.data["same"]))
}
