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
	"io"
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
// flush the names of all of them. The next write does so again, because the other process
// can have moved one in the meantime.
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

			*flushed = nil
			write(t, store, "a/b/second")
			assert.Subset(t, *flushed, []string{"a", "."})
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

// A directory that another process moves keeps its identity. A put in it flushes the
// parent that it is in now, also when that is one it has been in before.
func TestPutFlushesDirectoryThatWasMoved(t *testing.T) {
	store, dir := newKeyedStorage(t)
	t.Cleanup(store.Close)
	makeForeignDirs(t, dir, "x", "a", "b")
	makeForeignDirs(t, dir, "y")
	require.NoError(t, store.Put("x/a/b/object", strings.NewReader("content")))
	require.NoError(t, store.Put("y/object", strings.NewReader("content")))

	flushed, _ := recordFlushes(t)
	from := "x/a"
	for _, move := range []struct{ to, parent string }{{"y/a", "y"}, {"y/c", "y"}, {"x/a", "x"}} {
		require.NoError(t, os.Rename(filepath.Join(dir, from), filepath.Join(dir, move.to)))
		from = move.to
		*flushed = nil
		require.NoError(t, store.Put(move.to+"/b/object", strings.NewReader("content")))
		assert.Contains(t, *flushed, filepath.FromSlash(move.parent), move.to)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// Another process moves a directory while the body of an object comes in. Its name is
// flushed after that and before the object is in place.
func TestPutFlushesDirectoryThatMovedDuringTheWrite(t *testing.T) {
	store, _ := newRecordedStore(t)
	dir := store.path
	makeForeignDirs(t, dir, "x", "a")
	flushed, _ := recordFlushes(t)
	body := readerFunc(func([]byte) (int, error) {
		home, away := filepath.Join(dir, "x", "a"), filepath.Join(dir, "a")
		assert.NoError(t, os.Rename(home, away))
		assert.NoError(t, os.Rename(away, home))
		*flushed = nil
		return 0, io.EOF
	})
	require.NoError(t, store.Put("x/a/object", body))
	assert.Contains(t, *flushed, "x")
}

// A directory that was moved away and back is at the place where this process has flushed
// its name, and its entry there is a new one. The next put flushes it, and fails when it
// cannot.
func TestPutFlushesDirectoryThatCameBack(t *testing.T) {
	store, dir := newKeyedStorage(t)
	t.Cleanup(store.Close)
	makeForeignDirs(t, dir, "x", "a")
	require.NoError(t, store.Put("x/a/first", strings.NewReader("content")))

	home, away := filepath.Join(dir, "x", "a"), filepath.Join(dir, "a")
	require.NoError(t, os.Rename(home, away))
	require.NoError(t, os.Rename(away, home))

	flushed, broken := recordFlushes(t)
	*broken = errBroken
	require.ErrorIs(t, store.Put("x/a/second", strings.NewReader("content")), errBroken)
	*flushed, *broken = nil, nil
	require.NoError(t, store.Put("x/a/second", strings.NewReader("content")))
	assert.Contains(t, *flushed, "x")
}
