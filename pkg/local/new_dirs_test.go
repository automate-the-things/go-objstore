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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// setFlushParent replaces the flush of the parent of a new directory during a test.
func setFlushParent(t *testing.T, flush func(dir string) error) {
	t.Helper()
	original := flushParent
	t.Cleanup(func() { flushParent = original })
	flushParent = func(_ *os.Root, dir string) error { return flush(filepath.ToSlash(dir)) }
}

// The parent of each new directory is flushed, and of no other one.
func TestNewDirectoriesAreFlushed(t *testing.T) {
	root := openTestRoot(t, t.TempDir())
	var flushed []string
	setFlushParent(t, func(dir string) error {
		flushed = append(flushed, dir)
		return nil
	})
	for _, test := range []struct {
		dir  string
		want []string
	}{
		{"a/b/c", []string{".", "a", "a/b"}},
		{"a/b/c", nil},
		{"a/b/d/e", []string{"a/b", "a/b/d"}},
		{".", nil},
	} {
		flushed = nil
		require.NoError(t, mkdirAllPruneSafe(root, filepath.FromSlash(test.dir)))
		assert.Equal(t, test.want, flushed, test.dir)
		info, err := root.Stat(test.dir)
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	}
}

// A directory whose name could not be flushed is not left for the next call, which
// would take it for durable.
func TestNewDirectoryIsRemovedWhenNotFlushed(t *testing.T) {
	root := openTestRoot(t, t.TempDir())
	broken := errors.New("disk is gone")
	setFlushParent(t, func(dir string) error {
		if dir == "a" {
			return broken
		}
		return nil
	})
	for range 2 {
		require.ErrorIs(t, mkdirAllPruneSafe(root, filepath.Join("a", "b", "c")), broken)
		_, err := root.Stat(filepath.Join("a", "b"))
		require.ErrorIs(t, err, os.ErrNotExist)
	}
}

// A put and a multipart completion flush the parents of the directories that they
// create for the object, and again when its files are written, before the object is in
// place.
func TestWritesFlushParentsOfNewDirectories(t *testing.T) {
	store, ok := New().(*Local)
	require.True(t, ok)
	require.NoError(t, store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	t.Cleanup(store.Close)
	var flushed []string
	setFlushParent(t, func(dir string) error {
		keys, err := store.List("")
		assert.NoError(t, err)
		flushed = append(flushed, fmt.Sprintf("%s with %d objects", dir, len(keys)))
		return nil
	})

	require.NoError(t, store.Put("put/new/object", strings.NewReader("content")))
	assert.Equal(t, []string{". with 0 objects", "put with 0 objects", "put with 0 objects", ". with 0 objects"}, flushed)

	flushed = nil
	const key = "upload/new/object"
	id, err := store.InitiateMultipartUpload(t.Context(), key, nil)
	require.NoError(t, err)
	part, err := store.UploadPart(t.Context(), key, id, 1, strings.NewReader("upload"), 6)
	require.NoError(t, err)
	require.NoError(t, store.CompleteMultipartUpload(t.Context(), key, id,
		[]common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}))
	assert.Equal(t, []string{". with 1 objects", "upload with 1 objects", "upload with 1 objects", ". with 1 objects"}, flushed)
}

// A put into a directory that another put is still creating waits until the name of
// that directory is flushed.
func TestPutWaitsForDirectoryInCreation(t *testing.T) {
	store := New()
	require.NoError(t, store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	require.NoError(t, store.Put("new/first", strings.NewReader("content")))

	dirsInCreation.Lock()
	done := make(chan error, 1)
	go func() { done <- store.Put("new/second", strings.NewReader("content")) }()
	select {
	case err := <-done:
		t.Errorf("the put did not wait: %v", err)
		dirsInCreation.Unlock()
	case <-time.After(200 * time.Millisecond):
		dirsInCreation.Unlock()
		require.NoError(t, <-done)
	}
}

// A put below a directory whose name could not be flushed creates and flushes that
// directory again. It does not go on with the one that the failed put has left.
func TestPutBelowDirectoryThatWasNotFlushed(t *testing.T) {
	store := New()
	require.NoError(t, store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	flushing, second := make(chan struct{}), make(chan error, 1)
	var rootFlushes, durable atomic.Int32
	setFlushParent(t, func(dir string) error {
		if dir != "." {
			return nil
		}
		if rootFlushes.Add(1) > 1 {
			durable.Add(1)
			return nil
		}
		close(flushing)
		// Time for the second put to go below the new directory.
		time.Sleep(200 * time.Millisecond)
		return errBroken
	})
	go func() {
		<-flushing
		second <- store.Put("a/b/object", strings.NewReader("content"))
	}()

	require.ErrorIs(t, store.Put("a/object", strings.NewReader("content")), errBroken)
	require.NoError(t, <-second)
	// Once for the directory that it has created, and once before the object is in place.
	assert.Equal(t, int32(2), durable.Load(), "the name of the first directory was not flushed")
}
