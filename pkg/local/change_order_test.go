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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	orderedKey  = "reports/a"
	opPut       = "put"
	opDelete    = "delete"
	orderedWait = 500 * time.Millisecond
)

// orderLog keeps the operations in the order of their records. It calls during
// once, before it records an event with the operation at.
type orderLog struct {
	mu     sync.Mutex
	ops    map[string][]string
	at     string
	during func()
}

func (c *orderLog) RecordChange(event ChangeEvent) error {
	c.mu.Lock()
	var during func()
	if event.Operation == c.at {
		during, c.during = c.during, nil
	}
	c.mu.Unlock()
	if during != nil {
		during()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ops == nil {
		c.ops = make(map[string][]string)
	}
	c.ops[event.Key] = append(c.ops[event.Key], event.Operation)
	return nil
}

func (c *orderLog) recorded(key string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ops[key]
}

// interrupt calls during when the next event with the operation is recorded.
func (c *orderLog) interrupt(operation string, during func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.during = operation, during
}

// newOrderedPair returns two handles on one directory with one change log.
func newOrderedPair(t *testing.T) (first, second *Local, changes *orderLog) {
	t.Helper()
	changes = &orderLog{}
	dir := t.TempDir()
	handles := make([]*Local, 2)
	for i := range handles {
		store, ok := New().(*Local)
		require.True(t, ok)
		require.NoError(t, store.Configure(map[string]string{"path": dir}, common.Credentials{}))
		t.Cleanup(store.Close)
		store.SetChangeLog(changes)
		handles[i] = store
	}
	return handles[0], handles[1], changes
}

// startDuring starts change in the middle of a record, and lets the record go on
// when the change is complete or has waited for a while. The returned function
// waits for the change.
func startDuring(changes *orderLog, operation string, change func() error) (wait func() error) {
	done := make(chan struct{})
	var err error
	changes.interrupt(operation, func() {
		go func() {
			defer close(done)
			err = change()
		}()
		select {
		case <-done:
		case <-time.After(orderedWait):
		}
	})
	return func() error {
		<-done
		return err
	}
}

// meanwhile runs change in a goroutine of its own, as another caller does, and waits
// until it ends.
func meanwhile(change func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		change()
	}()
	<-done
}

// An object that is created again while its delete is recorded comes after the
// delete in the change log. Otherwise a replica would lose the new object. That
// holds also when another handle removes the empty directory in between, and for
// an object without a sidecar.
func TestDeleteIsRecordedBeforeNextWrite(t *testing.T) {
	for name, hasSidecar := range map[string]bool{"with sidecar": true, "without sidecar": false} {
		t.Run(name, func(t *testing.T) {
			eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
				store, other, changes := newOrderedPair(t)
				require.NoError(t, store.Put(orderedKey, strings.NewReader(oldContent)))
				if !hasSidecar {
					require.NoError(t, os.Remove(filepath.Join(store.path, orderedKey+metadataSuffix)))
				}
				wait := startDuring(changes, opDelete, func() error {
					other.pruneEmptyDirs(filepath.Dir(orderedKey))
					return write(other, orderedKey, newContent)
				})
				require.NoError(t, store.Delete(orderedKey))
				require.NoError(t, wait())

				assert.Equal(t, []string{opPut, opDelete, opPut}, changes.recorded(orderedKey))
				requireContent(t, store, orderedKey, newContent)
				_, err := store.GetMetadata(t.Context(), orderedKey)
				require.NoError(t, err)
			})
		})
	}
}

// An object that is deleted while its write is recorded has the delete as its
// last change.
func TestWriteIsRecordedBeforeNextDelete(t *testing.T) {
	eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
		store, other, changes := newOrderedPair(t)
		wait := startDuring(changes, opPut, func() error { return other.Delete(orderedKey) })
		require.NoError(t, write(store, orderedKey, newContent))
		require.NoError(t, wait())

		assert.Equal(t, []string{opPut, opDelete}, changes.recorded(orderedKey))
		_, err := store.Get(orderedKey)
		require.ErrorIs(t, err, common.ErrKeyNotFound)
	})
}

// A delete leaves nothing behind that keeps the directory of the object.
func TestRecordedDeleteRemovesDirectory(t *testing.T) {
	store, _, _ := newOrderedPair(t)
	require.NoError(t, store.Put(orderedKey, strings.NewReader(oldContent)))
	require.NoError(t, os.Remove(filepath.Join(store.path, orderedKey+metadataSuffix)))
	require.NoError(t, store.Delete(orderedKey))
	_, err := os.Stat(filepath.Join(store.path, "reports"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// A change log can read the store while it records a change, and another caller can change
// other objects then. A change of the same object waits for the record, also in a store without a change
// log. The delete then leaves the metadata of the object that this store has put.
func TestChangeLogUsesStoreWhileItRecords(t *testing.T) {
	store, other, changes := newOrderedPair(t)
	other.SetChangeLog(nil)
	require.NoError(t, store.Put(orderedKey, strings.NewReader(oldContent)))
	putAgain := make(chan error, 1)
	changes.interrupt(opDelete, func() {
		exists, err := store.Exists(context.Background(), orderedKey)
		assert.NoError(t, err)
		assert.False(t, exists)
		meanwhile(func() { assert.NoError(t, other.Put("reports/other", strings.NewReader(newContent))) })
		go func() { putAgain <- other.Put(orderedKey, strings.NewReader(newContent)) }()
		select {
		case err := <-putAgain:
			t.Error("the put did not wait for the record")
			putAgain <- err
		case <-time.After(orderedWait):
		}
	})
	require.NoError(t, store.Delete(orderedKey))
	require.NoError(t, <-putAgain)
	requireContent(t, store, orderedKey, newContent)
	metadata, err := store.GetMetadata(t.Context(), orderedKey)
	require.NoError(t, err)
	assert.Equal(t, int64(len(newContent)), metadata.Size)
}

// Writes and deletes of several objects through two handles all end, and the last
// recorded change of each object says whether it is there.
func TestRacingChangesEndAsRecorded(t *testing.T) {
	const rounds = 8
	keys := []string{orderedKey, "reports/b", "c"}
	store, other, changes := newOrderedPair(t)
	var calls sync.WaitGroup
	for _, handle := range []*Local{store, other} {
		for _, key := range keys {
			calls.Go(func() {
				for range rounds {
					assert.NoError(t, handle.Put(key, strings.NewReader(newContent)))
				}
			})
			calls.Go(func() {
				for range rounds {
					if err := handle.Delete(key); err != nil {
						assert.ErrorIs(t, err, common.ErrKeyNotFound)
					}
				}
			})
		}
	}
	calls.Wait()
	for _, key := range keys {
		exists, err := store.Exists(t.Context(), key)
		require.NoError(t, err)
		recorded := changes.recorded(key)
		require.NotEmpty(t, recorded)
		assert.Equal(t, exists, recorded[len(recorded)-1] == opPut, "last change of %s", key)
	}
}
