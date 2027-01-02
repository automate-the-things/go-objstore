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
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// shortDirDisk is a shortNameDisk on which a link with a short name stands for the
// short name of the directory that it leads to.
type shortDirDisk struct{ shortNameDisk }

func (d shortDirDisk) Lstat(name string) (fs.FileInfo, error) {
	if shortName.MatchString(path.Base(name)) {
		return fs.Stat(d.FS, name)
	}
	return d.shortNameDisk.Lstat(name)
}

// newShortDirStorage returns a store in which the directory long is also reached as
// short.
func newShortDirStorage(t *testing.T, long, short string) (*Local, string) {
	t.Helper()
	store, dir := newKeyedStorage(t)
	t.Cleanup(store.Close)
	store.names = func(root *os.Root) fs.FS { return shortDirDisk{shortNameDisk{root.FS()}} }
	require.NoError(t, os.MkdirAll(filepath.Join(dir, long), 0750))
	if err := os.Symlink(filepath.Base(long), filepath.Join(dir, short)); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	return store, dir
}

// No call reaches the state of an upload by the short name of the staging directory.
func TestShortNameOfStagingDirectoryIsRefused(t *testing.T) {
	store, dir := newShortDirStorage(t, stagingDir, "OBJSTO~1")
	upload, part := startUpload(t, store, "object", "content")
	key := "OBJSTO~1/" + upload + "/" + uploadFile
	record := filepath.Join(dir, stagingDir, upload, uploadFile)
	want, err := os.ReadFile(record)
	require.NoError(t, err)

	calls := map[string]func() error{
		"put": func() error { return store.Put(key, strings.NewReader("x")) },
		"get": func() error {
			body, err := store.Get(key)
			if err == nil {
				_ = body.Close()
			}
			return err
		},
		"exists": func() error {
			_, err := store.Exists(t.Context(), key)
			return err
		},
		"metadata": func() error {
			_, err := store.GetMetadata(t.Context(), key)
			return err
		},
		"metadata update": func() error {
			return store.UpdateMetadata(t.Context(), key, &common.Metadata{})
		},
		"multipart completion": func() error {
			id, staged := startUpload(t, store, key, "x")
			return store.CompleteMultipartUpload(t.Context(), key, id, []common.CompletedPart{staged})
		},
		"put of a new key": func() error {
			return store.Put("OBJSTO~1/new/object", strings.NewReader("x"))
		},
		"delete": func() error { return store.Delete(key) },
	}
	for name, call := range calls {
		var invalid *common.ValidationError
		require.ErrorAs(t, call(), &invalid, name)
		got, err := os.ReadFile(record)
		require.NoError(t, err, name)
		assert.Equal(t, want, got, name)
	}
	assert.NoDirExists(t, filepath.Join(dir, stagingDir, "new"))
	require.NoError(t, store.CompleteMultipartUpload(t.Context(), "object", upload, []common.CompletedPart{part}))
	requireContent(t, store, "object", "content")
}

// The key of an object below the short name of a directory is the one with the long
// name, at each level.
func TestShortNameOfDirectoryLeadsToLongName(t *testing.T) {
	store, _ := newShortDirStorage(t, "top/long directory", "top/LONGDI~1")
	root, err := store.fsRoot()
	require.NoError(t, err)
	for key, want := range map[string]string{
		"top/LONGDI~1/object":          "top/long directory/object",
		"top/LONGDI~1/sub/object":      "top/long directory/sub/object",
		"top/LONGDI~1/OTHER~1/object":  "top/long directory/OTHER~1/object",
		"top/MISSIN~1/LONGDI~1/object": "top/MISSIN~1/LONGDI~1/object",
		"top/long directory/object":    "top/long directory/object",
	} {
		got, err := store.storedKey(root, key)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}

	require.NoError(t, store.Put("top/LONGDI~1/object", strings.NewReader("content")))
	requireContent(t, store, "top/long directory/object", "content")
	found, err := store.Exists(t.Context(), "top/LONGDI~1/object")
	require.NoError(t, err)
	assert.True(t, found)
}
