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
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

// beforeDelete is a store that calls do before its first delete.
type beforeDelete struct {
	*extendedMockStorage
	once *sync.Once
	do   func()
}

func (s beforeDelete) DeleteWithContext(ctx context.Context, key string) error {
	s.once.Do(s.do)
	return s.extendedMockStorage.DeleteWithContext(ctx, key)
}

// deliveryLockKey is the key of the lock that the syncs of the policy p share.
func deliveryLockKey(t *testing.T, cl *JSONLChangeLog) string {
	t.Helper()
	key, err := absolutePath(deliveryLockPath(cl.filePath, "p"))
	require.NoError(t, err)
	return key
}

// A sync that has read a delete does not remove the object of a later put, which a
// second sync of the policy finds in the meantime. The second sync waits for the first
// one, and the put can still be recorded while the first one is at work.
func TestSyncIncrementalOneAtATime(t *testing.T) {
	for _, test := range []struct {
		name          string
		sameHandle    bool
		singleProcess bool
	}{
		{name: "same change log", sameHandle: true},
		{name: "second change log"},
		{name: "no file locks", singleProcess: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.singleProcess {
				setLockFile(t, func(*os.File) error { return errors.ErrUnsupported })
			}
			path := filepath.Join(t.TempDir(), "changes.jsonl")
			open := func() *JSONLChangeLog {
				cl, err := openJSONLChangeLog(path, 1<<20, false, test.singleProcess)
				require.NoError(t, err)
				t.Cleanup(func() { _ = cl.Close() })
				return cl
			}
			cl := open()
			other := cl
			if !test.sameHandle {
				other = open()
			}
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))

			first := newChangeLogSync()
			first.to.data["a"] = []byte("old")
			second := changeLogSync{from: first.from, to: first.to, Syncer: &Syncer{
				policy: first.policy, source: first.from, dest: first.to,
				logger: &mockLogger{}, auditLog: &mockAuditLogger{}, metrics: NewReplicationMetrics(),
			}}
			var group sync.WaitGroup
			var ended atomic.Bool
			first.dest = beforeDelete{first.to, &sync.Once{}, func() {
				first.store("a", "new")
				assert.NoError(t, other.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
				group.Go(func() {
					defer ended.Store(true)
					result, err := second.SyncIncremental(t.Context(), other)
					if assert.NoError(t, err) {
						assert.Equal(t, 1, result.Synced)
						assert.Zero(t, result.Deleted)
					}
				})
				key := deliveryLockKey(t, cl)
				assert.Eventually(t, func() bool { return ended.Load() || lockUsers(key) == 2 }, 10*time.Second, time.Millisecond)
				assert.False(t, ended.Load(), "the second sync did not wait")
			}}

			assert.Equal(t, 1, first.run(t, cl).Deleted)
			group.Wait()
			assert.Equal(t, "new", string(first.to.data["a"]))
			assert.Empty(t, pendingOperations(t, cl))
			assert.Zero(t, registeredLocks(t, filepath.Dir(path)))
		})
	}
}

// A sync waits for its turn only until its context ends, and then applies nothing. A
// sync of another policy and a writer do not wait.
func TestSyncIncrementalWaitsUntilContextEnds(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	unlock, err := lockDelivery(t.Context(), path, "p", false)
	require.NoError(t, err)
	waiting := newChangeLogSync()
	waiting.store("a", "content")

	ctx, cancel := context.WithCancel(t.Context())
	key := deliveryLockKey(t, cl)
	go func() {
		defer cancel()
		assert.Eventually(t, func() bool { return lockUsers(key) == 2 }, 10*time.Second, time.Millisecond)
	}()
	_, err = waiting.SyncIncremental(ctx, cl)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, waiting.to.data)

	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"}))
	other := newChangeLogSync()
	other.policy.ID = "q"
	other.store("a", "content")
	assert.Equal(t, 2, other.run(t, cl).Synced)

	unlock()
	waitForLockUsers(t, key, 0)
	_, err = waiting.SyncIncremental(ctx, cl)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 2, waiting.run(t, cl).Synced)
	assert.Zero(t, registeredLocks(t, filepath.Dir(path)))
}

// logHolders take the lock that all writers of the log share and return the function that
// releases it. A second open file stands in for another process.
func logHolders() map[string]func(t *testing.T, cl *JSONLChangeLog) (release func()) {
	otherProcess := func(t *testing.T, cl *JSONLChangeLog) func() {
		t.Helper()
		file, err := os.OpenFile(cl.filePath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		require.NoError(t, err)
		if err := lockLogFile(file, true); err != nil {
			_ = file.Close()
			t.Skipf("no file locks: %v", err)
		}
		return func() { assert.NoError(t, file.Close()) }
	}
	return map[string]func(t *testing.T, cl *JSONLChangeLog) func(){
		"other process": otherProcess,
		"other change log": func(t *testing.T, cl *JSONLChangeLog) func() {
			t.Helper()
			unlock, err := lockChangeLog(t.Context(), cl.filePath, false)
			require.NoError(t, err)
			return unlock
		},
		"writer that waits for another process": func(t *testing.T, cl *JSONLChangeLog) func() {
			t.Helper()
			release := otherProcess(t, cl)
			var writer sync.WaitGroup
			writer.Go(func() { assert.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "put"})) })
			waitForLockUsers(t, cl.filePath, 1)
			return func() {
				release()
				writer.Wait()
			}
		},
	}
}

// syncBriefly runs a sync with a short deadline while somebody has the log. When it does
// not end by itself, the test fails and release lets it go on.
func (s changeLogSync) syncBriefly(t *testing.T, cl ChangeLog, release func()) (*common.SyncResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	var result *common.SyncResult
	var err error
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		result, err = s.SyncIncremental(ctx, cl)
	}()
	select {
	case <-ended:
		release()
	case <-time.After(5 * time.Second):
		t.Error("the sync still waits after its deadline")
		release()
		<-ended
	}
	return result, err
}

// A sync that waits for the log to read it ends with its context. It has applied nothing,
// and it leaves neither lock behind.
func TestSyncIncrementalReadWaitEnds(t *testing.T) {
	for name, hold := range logHolders() {
		t.Run(name, func(t *testing.T) {
			inBothModes(t, func(t *testing.T, closeIdle bool) {
				cl := openChangeLog(t, filepath.Join(t.TempDir(), "changes.jsonl"), closeIdle)
				recordKeys(t, cl, "a")
				sync := newChangeLogSync()
				sync.store("a", "content")

				_, err := sync.syncBriefly(t, cl, hold(t, cl))
				require.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Empty(t, sync.to.data)
				assert.Zero(t, registeredLocks(t, filepath.Dir(cl.filePath)))

				assert.Positive(t, sync.run(t, cl).Synced)
				assert.Empty(t, pendingOperations(t, cl))
			})
		})
	}
}

// A sync that waits for the log to mark a change ends with its context too. The change is
// not marked, the result says so, and the next sync applies it again.
func TestSyncIncrementalAcknowledgeWaitEnds(t *testing.T) {
	for name, hold := range logHolders() {
		t.Run(name, func(t *testing.T) {
			inBothModes(t, func(t *testing.T, closeIdle bool) {
				cl := openChangeLog(t, filepath.Join(t.TempDir(), "changes.jsonl"), closeIdle)
				recordKeys(t, cl, "a")
				sync := newChangeLogSync()
				sync.store("a", "content")
				release := func() {}
				sync.afterCopy(func() { release = hold(t, cl) })

				result, err := sync.syncBriefly(t, cl, func() { release() })
				require.NoError(t, err)
				assert.Equal(t, 1, result.Synced)
				require.Len(t, result.Errors, 1)
				assert.Contains(t, result.Errors[0], "a: applied but not marked as processed")
				assert.Contains(t, result.Errors[0], context.DeadlineExceeded.Error())
				assert.Contains(t, pendingOperations(t, cl), "put")
				assert.Zero(t, registeredLocks(t, filepath.Dir(cl.filePath)))

				assert.Positive(t, sync.run(t, cl).Synced)
				assert.Empty(t, pendingOperations(t, cl))
			})
		})
	}
}

// After the end of the context nothing is read or marked, also when the log is free.
func TestEndedContextMarksNothing(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	event := pendingOf(t, cl, "a")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, cl.acknowledge(ctx, event, "p"), context.Canceled)
	_, err := cl.pending(ctx, "p")
	require.ErrorIs(t, err, context.Canceled)
	assertContent(t, path, lineA+"\n")
	require.NoError(t, cl.acknowledge(t.Context(), event, "p"))
	assert.Empty(t, pendingOperations(t, cl))
}

// syncHelperEnv holds the path of the log for the helper process of
// TestSyncIncrementalOtherProcess.
const syncHelperEnv = "OBJSTORE_TEST_SYNC_CHANGELOG"

// A sync also waits for one of the same policy in another process.
func TestSyncIncrementalOtherProcess(t *testing.T) {
	if path := os.Getenv(syncHelperEnv); path != "" {
		cl := openLog(t, path, 1<<20)
		helper := newChangeLogSync()
		helper.store("a", "content")
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		_, err := helper.SyncIncremental(ctx, cl)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		helper.policy.ID = "q"
		assert.Equal(t, 1, helper.run(t, cl).Synced)
		return
	}
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	unlock, err := lockDelivery(t.Context(), path, "p", false)
	require.NoError(t, err)
	defer unlock()

	helper := exec.Command(os.Args[0], "-test.run=^TestSyncIncrementalOtherProcess$") // #nosec G204 -- this test binary
	helper.Env = append(os.Environ(), syncHelperEnv+"="+path)
	output, err := helper.CombinedOutput()
	require.NoError(t, err, string(output))
	assert.Equal(t, []string{"put"}, pendingOperations(t, cl))
}

// Where the syncs of other processes cannot be kept out, no sync starts, unless the log
// was opened for a single process.
func TestSyncIncrementalWithoutDeliveryLock(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	setLockFile(t, func(file *os.File) error {
		if strings.HasSuffix(file.Name(), ".lock") {
			return nil
		}
		return errors.ErrUnsupported
	})
	refused := newChangeLogSync()
	refused.store("a", "content")
	_, err := refused.SyncIncremental(t.Context(), cl)
	require.ErrorIs(t, err, errors.ErrUnsupported)
	require.ErrorContains(t, err, `the policy "p"`)
	assert.Empty(t, refused.to.data)

	single, err := NewSingleProcessJSONLChangeLog(path, 1<<20)
	require.NoError(t, err)
	t.Cleanup(func() { _ = single.Close() })
	assert.Equal(t, 1, refused.run(t, single).Synced)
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

// A change of a local source whose key the local backend refuses is not applied to the
// object that the cleaned key names. It stays pending with an error, and the changes
// after it are applied.
func TestSyncIncrementalKeepsInvalidLocalKey(t *testing.T) {
	for _, key := range []string{"/a", "../a", "b/../a", "b//../a", "//a", "a/../../a"} {
		for _, operation := range []string{operationPut, operationDelete} {
			t.Run(operation+" "+key, func(t *testing.T) {
				cl, _ := openLogWith(t, "", 1<<20)
				require.NoError(t, cl.RecordChange(ChangeEvent{Key: key, Operation: operation}))
				require.NoError(t, cl.RecordChange(ChangeEvent{Key: "./later", Operation: operationPut}))
				sync := newChangeLogSync()
				sync.policy.SourceBackend = backendLocal
				sync.store("a", "source")
				sync.store("later", "content")
				sync.to.data["a"] = []byte("replica")

				result := sync.run(t, cl)
				assert.Equal(t, 1, result.Failed)
				assert.Equal(t, 1, result.Synced)
				assert.Zero(t, result.Deleted)
				require.Len(t, result.Errors, 1)
				assert.Contains(t, result.Errors[0], key+": ")
				assert.Equal(t, "replica", string(sync.to.data["a"]))
				assert.Contains(t, sync.to.data, "later")
				assert.Equal(t, []string{operation}, pendingOperations(t, cl))
			})
		}
	}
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
