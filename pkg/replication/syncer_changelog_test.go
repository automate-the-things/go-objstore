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
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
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

// A delete that is recorded during the copy and takes the log over its maximum
// size stays pending as well. The log is rotated when the delete is processed.
func TestSyncIncrementalKeepsChangeThatFillsLog(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", int64(len(lineA))+2)
	require.NoError(t, cl.SetPolicies([]string{"p"}))
	sync := newChangeLogSync()
	sync.store("a", "content")
	sync.afterCopy(func() {
		delete(sync.from.data, "a")
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))
	})

	assert.Equal(t, 1, sync.run(t, cl).Synced)
	assert.Empty(t, backupsOf(t, path))
	assert.Equal(t, []string{"delete"}, pendingOperations(t, cl))

	assert.Equal(t, 1, sync.run(t, cl).Deleted)
	assert.NotContains(t, sync.to.data, "a")
	assert.Len(t, backupsOf(t, path), 1)
	assertContent(t, path, "")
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

// The result names each change that was applied but not acknowledged. It stays
// pending, and the next sync applies it again.
func TestSyncIncrementalReportsFailedAcknowledgement(t *testing.T) {
	cl, _ := openLogWith(t, "", 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "delete"}))
	sync := newChangeLogSync()
	sync.store("a", "content")
	setRename(t, func(_, _ string) error { return errors.New("disk is gone") })

	result := sync.run(t, cl)
	assert.Equal(t, 1, result.Synced)
	assert.Equal(t, 1, result.Deleted)
	assert.Zero(t, result.Failed)
	require.Len(t, result.Errors, 2)
	for i, key := range []string{"a", "b"} {
		assert.Contains(t, result.Errors[i], key+": applied but not marked as processed: ")
		assert.Contains(t, result.Errors[i], "disk is gone")
	}
	assert.Equal(t, []string{"put", "delete"}, pendingOperations(t, cl))

	setRename(t, os.Rename)
	assert.Empty(t, sync.run(t, cl).Errors)
	assert.Empty(t, pendingOperations(t, cl))
}

// countingAudit counts the audit records.
type countingAudit struct {
	mockAuditLogger
	records int
}

func (a *countingAudit) LogObjectMutation(context.Context, auditlog.EventType, string, string, string, string, string, string, int64, auditlog.Result, error) error {
	a.records++
	return nil
}

// A delete that was applied but not acknowledged is acknowledged by the next sync,
// although the local and the memory backend then return an error for the missing
// object. The log is rotated after it, and the audit log has the delete once.
func TestSyncIncrementalSettlesDeleteOnRetry(t *testing.T) {
	for name, dest := range map[string]common.Storage{"local": local.New(), "memory": memory.New()} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, dest.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
			require.NoError(t, dest.Put("a", strings.NewReader("content")))
			assertDeleteSettlesOnRetry(t, dest)
		})
	}
}

// The same holds for a destination in GCS and in Azure, when the build has them.
// Both services answer the second delete with status 404.
func TestSyncIncrementalSettlesCloudDeleteOnRetry(t *testing.T) {
	for _, backend := range []string{"gcs", "azure"} {
		t.Run(backend, func(t *testing.T) {
			var deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method != http.MethodDelete:
					w.WriteHeader(http.StatusBadRequest)
				case deletes.Add(1) > 1 && backend == "gcs":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":{"code":404,"message":"No such object: bucket/a"}}`))
				case deletes.Load() > 1:
					w.Header().Set("x-ms-error-code", "BlobNotFound")
					w.WriteHeader(http.StatusNotFound)
				case backend == "azure":
					w.WriteHeader(http.StatusAccepted)
				default:
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			t.Cleanup(server.Close)
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)

			dest, err := factory.NewStorage(backend, map[string]string{
				"bucket":        "bucket",
				"accountName":   "account",
				"containerName": "container",
				"endpoint":      server.URL + "/account",
			}, common.Credentials{Secret: newHandle(t, "c2VjcmV0")})
			if errors.Is(err, factory.ErrUnknownBackend) {
				t.Skipf("the build has no %s backend", backend)
			}
			require.NoError(t, err)
			assertDeleteSettlesOnRetry(t, dest)
		})
	}
}

// A status 404 that does not name the object, such as that of a proxy, settles
// no delete while the bucket still lists the object. The delete stays pending
// until a sync finds that the object is gone.
func TestSyncIncrementalKeepsDeleteOfListedObject(t *testing.T) {
	var gone atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Not Found"}}`))
		case gone.Load():
			_, _ = w.Write([]byte(`{"kind":"storage#objects"}`))
		default:
			_, _ = w.Write([]byte(`{"kind":"storage#objects","items":[{"name":"a"}]}`))
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	dest, err := factory.NewStorage("gcs", map[string]string{"bucket": "bucket"}, common.Credentials{})
	if errors.Is(err, factory.ErrUnknownBackend) {
		t.Skip("the build has no gcs backend")
	}
	require.NoError(t, err)

	cl, _ := openLogWith(t, "", 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))
	sync := newChangeLogSync()
	sync.dest = dest

	result := sync.run(t, cl)
	assert.Zero(t, result.Deleted)
	assert.Equal(t, 1, result.Failed)
	assert.Equal(t, []string{"delete"}, pendingOperations(t, cl))

	gone.Store(true)
	result = sync.run(t, cl)
	assert.Equal(t, 1, result.Deleted)
	assert.Zero(t, result.Failed)
	assert.Empty(t, pendingOperations(t, cl))
}

// assertDeleteSettlesOnRetry deletes the object a, which dest has, in a sync that
// cannot acknowledge the change, and checks that the next sync settles it.
func assertDeleteSettlesOnRetry(t *testing.T, dest common.Storage) {
	t.Helper()
	cl, path := openLogWith(t, "", 1)
	require.NoError(t, os.WriteFile(path+".policy", []byte(`["p"]`), 0o600))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))
	sync := newChangeLogSync()
	audit := &countingAudit{}
	sync.dest, sync.auditLog = dest, audit

	setRename(t, func(_, _ string) error { return errors.New("disk is gone") })
	result := sync.run(t, cl)
	assert.Equal(t, 1, result.Deleted)
	require.Len(t, result.Errors, 1)
	require.ErrorIs(t, dest.Delete("a"), common.ErrKeyNotFound)

	setRename(t, os.Rename)
	result = sync.run(t, cl)
	assert.Equal(t, 1, result.Deleted)
	assert.Zero(t, result.Failed)
	assert.Empty(t, result.Errors)
	assert.Empty(t, pendingOperations(t, cl))
	assert.Len(t, backupsOf(t, path), 1)
	assert.Equal(t, 1, audit.records)
}

// assertAppliedNotMarked checks that a sync counts its one change as synced and
// says that the change could not be marked as processed.
func assertAppliedNotMarked(t *testing.T, result *common.SyncResult) {
	t.Helper()
	assert.Equal(t, 1, result.Synced)
	assert.Zero(t, result.Failed)
	assert.Equal(t, []string{"a: applied but not marked as processed: " + errChangeEventRotated.Error()}, result.Errors)
}

// When the log is rotated during the copy, the line of the copied change can
// belong to another change of the same key, which stays pending. The result says
// that the copied change was not marked.
func TestSyncIncrementalAfterRotation(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	writer := openLog(t, path, 1<<20)
	sync := newChangeLogSync()
	sync.store("a", "content")
	sync.afterCopy(func() {
		require.NoError(t, writer.Rotate())
		require.NoError(t, writer.RecordChange(ChangeEvent{Key: "a", Operation: "put", Timestamp: time.Now()}))
	})

	assertAppliedNotMarked(t, sync.run(t, cl))
	assert.Equal(t, []string{"put"}, pendingOperations(t, cl))
	result := sync.run(t, cl)
	assert.Equal(t, 1, result.Synced)
	assert.Empty(t, result.Errors)
	assert.Empty(t, pendingOperations(t, cl))

	// An empty new log has no line for the change either.
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
	sync.afterCopy(func() { require.NoError(t, writer.Rotate()) })
	assertAppliedNotMarked(t, sync.run(t, cl))
	assertContent(t, path, "")
}

// The change that takes the line of the copied one after a rotation can also
// have the same fields: the caller sets the timestamp, the ETag is optional and
// another content can have the same size. It stays pending, and the next sync
// copies the new content. The copied change can come from a version that wrote
// no id.
func TestSyncIncrementalAfterRotationSameFields(t *testing.T) {
	change := ChangeEvent{Key: "a", Operation: "put", Timestamp: time.Now().UTC(), Size: 3}
	old, err := json.Marshal(change)
	require.NoError(t, err)
	for name, record := range map[string]func(*JSONLChangeLog, string) error{
		"with id":    func(cl *JSONLChangeLog, _ string) error { return cl.RecordChange(change) },
		"without id": func(_ *JSONLChangeLog, path string) error { return os.WriteFile(path, append(old, '\n'), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			cl, path := openLogWith(t, "", 1<<20)
			require.NoError(t, record(cl, path))
			sync := newChangeLogSync()
			sync.store("a", "old")
			sync.afterCopy(func() {
				require.NoError(t, cl.Rotate())
				sync.store("a", "new")
				require.NoError(t, cl.RecordChange(change))
			})

			assertAppliedNotMarked(t, sync.run(t, cl))
			assert.Equal(t, []string{"put"}, pendingOperations(t, cl))
			assert.Equal(t, 1, sync.run(t, cl).Synced)
			assert.Equal(t, "new", string(sync.to.data["a"]))
			assert.Empty(t, pendingOperations(t, cl))
		})
	}
}
