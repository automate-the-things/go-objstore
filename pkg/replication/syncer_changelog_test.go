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
	"io"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// changeLogSync is a syncer for the policy p between two stores.
type changeLogSync struct {
	*Syncer
	from, to *extendedMockStorage
}

func newChangeLogSync() changeLogSync {
	from, to := newExtendedMockStorage(), newExtendedMockStorage()
	return changeLogSync{from: from, to: to, Syncer: &Syncer{
		policy:   common.ReplicationPolicy{ID: "p"},
		source:   from,
		dest:     to,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}}
}

// noDelete is a store that refuses each delete.
type noDelete struct{ *extendedMockStorage }

func (noDelete) DeleteWithContext(context.Context, string) error {
	return errors.New("delete failed")
}

// store puts an object into the source.
func (s changeLogSync) store(key, content string) {
	s.from.data[key] = []byte(content)
	s.from.objects[key] = &common.Metadata{Size: int64(len(content))}
}

// afterCopy calls do once, after the next copy to the destination.
func (s changeLogSync) afterCopy(do func()) {
	s.to.putWithMetaFn = func(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
		s.to.putWithMetaFn = s.to.defaultPutWithMetadata
		err := s.to.defaultPutWithMetadata(ctx, key, data, metadata)
		do()
		return err
	}
}

func (s changeLogSync) run(t *testing.T, cl ChangeLog) *common.SyncResult {
	t.Helper()
	result, err := s.SyncIncremental(t.Context(), cl)
	require.NoError(t, err)
	return result
}

// pendingOperations returns the operations that the policy p has not processed.
func pendingOperations(t *testing.T, cl *JSONLChangeLog) []string {
	t.Helper()
	events, err := cl.GetUnprocessed("p")
	require.NoError(t, err)
	var operations []string
	for _, event := range events {
		operations = append(operations, event.Operation)
	}
	return operations
}

// A delete that is recorded for a key while the sync copies its object stays
// pending, no matter which change log records it. The next sync applies it.
func TestSyncIncrementalKeepsLaterChange(t *testing.T) {
	for name, sameHandle := range map[string]bool{"same change log": true, "second change log": false} {
		t.Run(name, func(t *testing.T) {
			cl, path := openLogWith(t, lineA+"\n", 1<<20)
			writer := cl
			if !sameHandle {
				writer = openLog(t, path, 1<<20)
			}
			sync := newChangeLogSync()
			sync.store("a", "content")
			sync.afterCopy(func() {
				delete(sync.from.data, "a")
				require.NoError(t, writer.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))
			})

			assert.Equal(t, 1, sync.run(t, cl).Synced)
			assert.Equal(t, []string{"delete"}, pendingOperations(t, cl))
			assert.Contains(t, sync.to.data, "a")

			assert.Equal(t, 1, sync.run(t, cl).Deleted)
			assert.Empty(t, pendingOperations(t, cl))
			assert.NotContains(t, sync.to.data, "a")
		})
	}
}

// A later change of the same key that was read but could not be applied is not
// acknowledged together with the earlier one.
func TestSyncIncrementalKeepsFailedChange(t *testing.T) {
	cl, _ := openLogWith(t, lineA+"\n", 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))
	sync := newChangeLogSync()
	sync.store("a", "content")
	sync.dest = noDelete{sync.to}

	result := sync.run(t, cl)
	assert.Equal(t, 1, result.Synced)
	assert.Equal(t, 1, result.Failed)
	assert.Equal(t, []string{"delete"}, pendingOperations(t, cl))
}

// A change that was applied also settles an earlier one of the same key that
// failed. A failed delete that ran again later would remove the new object.
func TestSyncIncrementalSettlesEarlierChange(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
	sync := newChangeLogSync()
	sync.store("a", "content")
	sync.dest = noDelete{sync.to}

	result := sync.run(t, cl)
	assert.Equal(t, 1, result.Synced)
	assert.Equal(t, 1, result.Failed)
	assert.Empty(t, pendingOperations(t, cl))
}

// When the log is rotated during the copy, the line of the copied change can
// belong to another change of the same key, which stays pending.
func TestSyncIncrementalAfterRotation(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	writer := openLog(t, path, 1<<20)
	sync := newChangeLogSync()
	sync.store("a", "content")
	sync.afterCopy(func() {
		require.NoError(t, writer.Rotate())
		require.NoError(t, writer.RecordChange(ChangeEvent{Key: "a", Operation: "put", Timestamp: time.Now()}))
	})

	assert.Equal(t, 1, sync.run(t, cl).Synced)
	assert.Equal(t, []string{"put"}, pendingOperations(t, cl))
	assert.Equal(t, 1, sync.run(t, cl).Synced)
	assert.Empty(t, pendingOperations(t, cl))

	// An empty new log has no line for the change either.
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
	sync.afterCopy(func() { require.NoError(t, writer.Rotate()) })
	assert.Equal(t, 1, sync.run(t, cl).Synced)
	assertContent(t, path, "")
}
