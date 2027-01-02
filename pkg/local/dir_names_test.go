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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// makeForeignDirs creates the directories the way another process does it that has not
// flushed their names yet.
func makeForeignDirs(t *testing.T, elem ...string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(elem...), 0750))
}

// recordFlushes returns the parents that are flushed from now on, and an error that
// each flush returns while it is set.
func recordFlushes(t *testing.T) (flushed *[]string, broken *error) {
	t.Helper()
	flushed, broken = new([]string), new(error)
	setFlushParent(t, func(dir string) error {
		*flushed = append(*flushed, dir)
		return *broken
	})
	return flushed, broken
}

// A put and a multipart completion below directories that another process has created
// flush the names of all of them, and do so once.
func TestWritesFlushDirectoriesOfAnotherProcess(t *testing.T) {
	writes := map[string]func(t *testing.T, store *Local, key string){
		"put": func(t *testing.T, store *Local, key string) {
			t.Helper()
			require.NoError(t, store.Put(key, strings.NewReader("content")))
		},
		"multipart completion": func(t *testing.T, store *Local, key string) {
			t.Helper()
			id, part := startUpload(t, store, key, "content")
			require.NoError(t, store.CompleteMultipartUpload(t.Context(), key, id, []common.CompletedPart{part}))
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			store, dir := newKeyedStorage(t)
			t.Cleanup(store.Close)
			makeForeignDirs(t, dir, "a", "b")
			flushed, _ := recordFlushes(t)

			write(t, store, "a/b/first")
			assert.Subset(t, *flushed, []string{"a", "."})

			root, err := store.fsRoot()
			require.NoError(t, err)
			if _, known := nameOfDirectory(root, "a"); !known {
				return // the file system does not tell the directories apart
			}
			*flushed = nil
			write(t, store, "a/b/second")
			assert.Empty(t, *flushed)
		})
	}
}

// A put below a directory of another process fails when the name of that directory
// cannot be flushed. The next put flushes it again.
func TestPutFailsWhenForeignDirectoryIsNotFlushed(t *testing.T) {
	store, dir := newKeyedStorage(t)
	t.Cleanup(store.Close)
	makeForeignDirs(t, dir, "a")
	flushed, broken := recordFlushes(t)
	*broken = errBroken

	require.ErrorIs(t, store.Put("a/object", strings.NewReader("content")), errBroken)
	_, err := store.Get("a/object")
	require.ErrorIs(t, err, common.ErrKeyNotFound)
	left, err := os.ReadDir(filepath.Join(dir, "a"))
	require.NoError(t, err)
	assert.Empty(t, left)

	*flushed, *broken = nil, nil
	require.NoError(t, store.Put("a/object", strings.NewReader("content")))
	assert.Contains(t, *flushed, ".")
}

// A directory that another process removes and creates again is a new one, also when
// the file system gives it the inode of the old one.
func TestPutFlushesDirectoryThatWasCreatedAgain(t *testing.T) {
	store, dir := newKeyedStorage(t)
	t.Cleanup(store.Close)
	flushed, _ := recordFlushes(t)
	for i := range 3 {
		makeForeignDirs(t, dir, "a")
		*flushed = nil
		require.NoError(t, store.Put("a/object", strings.NewReader("content")))
		assert.Contains(t, *flushed, ".", "round %d", i)
		require.NoError(t, os.RemoveAll(filepath.Join(dir, "a")))
	}
}

// A directory that moves keeps its identity. A put in it flushes the parent that it is
// in now, also when that is one it has been in before, and the next put does not.
func TestPutFlushesDirectoryThatWasMoved(t *testing.T) {
	store, dir := newKeyedStorage(t)
	t.Cleanup(store.Close)
	makeForeignDirs(t, dir, "x", "a", "b")
	makeForeignDirs(t, dir, "y")
	require.NoError(t, store.Put("x/a/b/object", strings.NewReader("content")))
	require.NoError(t, store.Put("y/object", strings.NewReader("content")))
	root, err := store.fsRoot()
	require.NoError(t, err)
	_, known := nameOfDirectory(root, "x")

	flushed, _ := recordFlushes(t)
	from := "x/a"
	for _, move := range []struct{ to, parent string }{{"y/a", "y"}, {"y/c", "y"}, {"x/a", "x"}} {
		require.NoError(t, os.Rename(filepath.Join(dir, from), filepath.Join(dir, move.to)))
		from = move.to
		*flushed = nil
		require.NoError(t, store.Put(move.to+"/b/object", strings.NewReader("content")))
		assert.Contains(t, *flushed, filepath.FromSlash(move.parent), move.to)
		if !known {
			continue // the file system does not tell the directories apart
		}
		assert.Len(t, *flushed, 1, move.to)
		*flushed = nil
		require.NoError(t, store.Put(move.to+"/b/object", strings.NewReader("content")))
		assert.Empty(t, *flushed, move.to)
	}
}

// The memory of flushed names does not grow without a limit.
func TestNameMemoryIsBounded(t *testing.T) {
	memory := nameMemory{limit: 2}
	place := directoryPlace{entry: "a"}
	for i := range uint64(5) {
		memory.add(directoryName{inode: i}, place)
		assert.True(t, memory.has(directoryName{inode: i}, place), fmt.Sprint(i))
		assert.LessOrEqual(t, len(memory.names), 2)
	}
	assert.False(t, memory.has(directoryName{inode: 0}, place))
}
