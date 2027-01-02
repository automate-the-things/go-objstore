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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// requireEnds returns the result of a call that must not wait for ever.
func requireEnds(t *testing.T, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the call did not end")
		return nil
	}
}

// requireNoTurns checks that no call has a turn or waits for one.
func requireNoTurns(t *testing.T) {
	t.Helper()
	turns.Lock()
	defer turns.Unlock()
	require.Empty(t, turns.of)
}

// Where the disk keeps two names apart that differ only in the letter case, one object can
// be changed while a change of the other is recorded.
func TestOtherSpellingChangesDuringRecord(t *testing.T) {
	const upper = "reports/A"
	probe := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(probe, "a"), nil, 0600))
	if _, err := os.Stat(filepath.Join(probe, "A")); err == nil {
		t.Skip("the disk ignores the letter case")
	}
	for name, single := range map[string]bool{"lock files": false, "single process": true} {
		for _, operation := range []string{opPut, opDelete} {
			t.Run(name+" "+operation, func(t *testing.T) {
				store, other, changes := newOrderedPair(t)
				store.singleProcess, other.singleProcess = single, single
				require.NoError(t, store.Put(orderedKey, strings.NewReader(oldContent)))
				changes.interrupt(operation, func() {
					meanwhile(func() {
						assert.NoError(t, other.Put(orderedKey, strings.NewReader(newContent)))
						assert.NoError(t, other.UpdateMetadata(context.Background(), orderedKey, &common.Metadata{}))
						assert.NoError(t, other.Delete(orderedKey))
					})
				})
				require.NoError(t, requireEnds(t, func() error {
					if err := store.Put(upper, strings.NewReader(newContent)); err != nil || operation == opPut {
						return err
					}
					return store.Delete(upper)
				}))
				require.Equal(t, []string{opPut, opPut, opDelete}, changes.recorded(orderedKey))
				entries, err := os.ReadDir(store.path)
				require.NoError(t, err)
				if operation == opDelete {
					require.Empty(t, entries, "nothing of the two objects stays")
				}
				requireNoTurns(t)
			})
		}
	}
}

// Two names that the directory takes for one file have one turn. A link stands in for a
// disk that ignores the letter case: the second name leads to the file of the first.
func TestOneFileHasOneTurn(t *testing.T) {
	path := t.TempDir()
	root := openTestRoot(t, path)
	dir, err := openObjectDir(root, "a")
	require.NoError(t, err)
	defer func() { _ = dir.Close() }()
	release, err := takeTurn(t.Context(), dir, "a")
	require.NoError(t, err)

	// Different files: both have their turn at the same time.
	releaseOther, err := takeTurn(t.Context(), dir, "A")
	require.NoError(t, err)
	releaseOther()

	if err := os.Symlink(probeName("a"), filepath.Join(path, probeName("A"))); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = takeTurn(ctx, dir, "A")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	waited := make(chan func(), 1)
	go func() {
		release, err := takeTurn(context.Background(), dir, "A")
		assert.NoError(t, err)
		waited <- release
	}()
	select {
	case <-waited:
		t.Fatal("two calls have the turn at the same time")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	(<-waited)()
	requireNoTurns(t)
	require.NoFileExists(t, filepath.Join(path, probeName("a")))
}

// A file that a stopped process has left while it compared two names does not keep a
// bucket, and it is not an object.
func TestLeftProbeFile(t *testing.T) {
	dir := t.TempDir()
	buckets, err := NewBuckets(map[string]string{settingBucketRoot: dir})
	require.NoError(t, err)
	require.NoError(t, buckets.CreateBucket(t.Context(), "bkt"))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bkt", probeName("a")), nil, 0600))
	store, err := buckets.Bucket(t.Context(), "bkt")
	require.NoError(t, err)
	keys, err := store.List("")
	require.NoError(t, err)
	require.Empty(t, keys)
	require.NoError(t, buckets.DeleteBucket(t.Context(), "bkt"))
}
