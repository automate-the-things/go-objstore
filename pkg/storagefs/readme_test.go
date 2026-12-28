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

package storagefs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// keysUnder returns every key that starts with prefix, from all pages.
func keysUnder(ctx context.Context, storage common.Storage, prefix string) ([]string, error) {
	var keys []string
	opts := &common.ListOptions{Prefix: prefix}
	for {
		page, err := storage.ListWithOptions(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, object := range page.Objects {
			keys = append(keys, object.Key)
		}
		if page.NextToken == "" {
			return keys, nil
		}
		opts.ContinueFrom = page.NextToken
	}
}

// checkDirectoryRecord returns an error unless the metadata stored at key
// describes a directory.
func checkDirectoryRecord(ctx context.Context, storage common.Storage, key string) error {
	reader, err := storage.GetWithContext(ctx, key)
	if err != nil {
		return err
	}
	var record struct {
		IsDir bool `json:"isDir"`
	}
	err = json.NewDecoder(reader).Decode(&record)
	if closeErr := reader.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("read metadata %q: %w", key, err)
	}
	if !record.IsDir {
		return fmt.Errorf("metadata %q belongs to a regular file", key)
	}
	return nil
}

// removeTree deletes the directory dir and everything in it.
// dir is a clean relative path such as "logs" or "path/to/dir". The function
// refuses every other path, and ".meta" with all paths under it, before it
// calls the storage. It refuses the name of a regular file before it deletes
// anything.
func removeTree(ctx context.Context, storage common.Storage, dir string) error {
	// ValidPath accepts a backslash, which separates directories on Windows
	if !iofs.ValidPath(dir) || dir == "." || strings.Contains(dir, `\`) {
		return fmt.Errorf("directory %q is not a clean relative path", dir)
	}
	if dir == ".meta" || strings.HasPrefix(dir, ".meta/") {
		return fmt.Errorf("directory %q holds the metadata of the filesystem", dir)
	}

	// The two prefixes have no "/" at the end, so they also find dir itself, and
	// neighbors such as "logs-old", which are left out here
	dataKeys, err := keysUnder(ctx, storage, dir)
	if err != nil {
		return err
	}
	// An object that was not stored through StorageFS has no metadata, so only
	// its data key shows that dir is a regular file
	if slices.Contains(dataKeys, dir) {
		return fmt.Errorf("%q is a regular file", dir)
	}
	ownKey := ".meta/" + dir
	metaKeys, err := keysUnder(ctx, storage, ownKey)
	if err != nil {
		return err
	}
	var keys []string
	for _, key := range dataKeys {
		if strings.HasPrefix(key, dir+"/") {
			keys = append(keys, key)
		}
	}
	for _, key := range metaKeys {
		if strings.HasPrefix(key, ownKey+"/") {
			keys = append(keys, key)
		}
	}
	// The directory has its own metadata only when Mkdir or MkdirAll created
	// it. A regular file named dir has its metadata at the same key
	if slices.Contains(metaKeys, ownKey) {
		if err := checkDirectoryRecord(ctx, storage, ownKey); err != nil {
			return err
		}
		keys = append(keys, ownKey)
	}

	for _, key := range keys {
		if err := storage.DeleteWithContext(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// TestReadmeRemoveTree_IsThisCode keeps the example in the guide and the
// functions tested here the same.
func TestReadmeRemoveTree_IsThisCode(t *testing.T) {
	source, err := os.ReadFile("readme_test.go")
	require.NoError(t, err)
	_, code, found := strings.Cut(string(source), "\n// keysUnder returns")
	require.True(t, found)
	code, _, found = strings.Cut(code, "\n// TestReadmeRemoveTree_IsThisCode")
	require.True(t, found)

	guide, err := os.ReadFile("../../docs/storagefs/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "\n// keysUnder returns"+strings.ReplaceAll(strings.TrimRight(code, "\n"), "\t", "    ")+"\n```\n")
}

// storedKeys returns every key of a storage that holds less than one page.
func storedKeys(t *testing.T, storage common.Storage) []string {
	t.Helper()
	page, err := storage.ListWithOptions(t.Context(), &common.ListOptions{})
	require.NoError(t, err)
	require.Empty(t, page.NextToken)
	keys := make([]string, 0, len(page.Objects))
	for _, object := range page.Objects {
		keys = append(keys, object.Key)
	}
	return keys
}

func newTreeStorage(t *testing.T) common.Storage {
	t.Helper()
	storage := memory.New()
	for _, key := range []string{
		"logs/.dir", "logs/a.txt", "logs/old/b.txt", "logs-old/c.txt",
		".meta/logs", ".meta/logs/a.txt", ".meta/logs/old/b.txt", ".meta/logs-old/c.txt",
	} {
		require.NoError(t, storage.PutWithContext(t.Context(), key, strings.NewReader(`{"isDir":true}`)))
	}
	return storage
}

func TestReadmeRemoveTree_DeletesOnlyTheDirectory(t *testing.T) {
	storage := newTreeStorage(t)
	require.NoError(t, removeTree(t.Context(), storage, "logs"))
	assert.ElementsMatch(t, []string{"logs-old/c.txt", ".meta/logs-old/c.txt"}, storedKeys(t, storage))
}

// noCallStorage panics on every call: the embedded interface is nil.
type noCallStorage struct{ common.Storage }

func TestReadmeRemoveTree_RefusesBeforeAnyCall(t *testing.T) {
	for _, dir := range []string{".meta", ".meta/logs", ".meta/logs/old", "", ".", "..", "/logs", "logs/", "logs/../.meta", "./.meta", `.meta\logs`, `logs\old`} {
		assert.NotPanics(t, func() {
			assert.Error(t, removeTree(t.Context(), noCallStorage{}, dir), "directory %q", dir)
		}, "directory %q", dir)
	}
}

// writeTreeFile stores a file through StorageFS.
func writeTreeFile(t *testing.T, storage common.Storage, name, content string) {
	t.Helper()
	file, err := New(storage).OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	_, err = file.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

// metadataHookStorage runs beforeMetadata once, before it stores the first
// metadata record.
type metadataHookStorage struct {
	common.Storage
	beforeMetadata func()
}

func (s *metadataHookStorage) Put(key string, data io.Reader) error {
	if hook := s.beforeMetadata; hook != nil && strings.HasPrefix(key, ".meta/") {
		s.beforeMetadata = nil
		hook()
	}
	return s.Storage.Put(key, data)
}

// TestReadmeFlushOrder_TwoHandles shows why the guide asks for one flush of a
// path at a time: a second handle that flushes between the two writes of the
// first leaves its content with the metadata of the first.
func TestReadmeFlushOrder_TwoHandles(t *testing.T) {
	const first, second = "first, longer content", "second"
	open := func(t *testing.T, storage common.Storage, content string) File {
		t.Helper()
		file, err := New(storage).OpenFile("report.txt", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		require.NoError(t, err)
		_, err = file.Write([]byte(content))
		require.NoError(t, err)
		return file
	}
	stored := func(t *testing.T, storage common.Storage) (string, int64) {
		t.Helper()
		reader, err := storage.GetWithContext(t.Context(), "report.txt")
		require.NoError(t, err)
		content, err := io.ReadAll(reader)
		require.NoError(t, err)
		require.NoError(t, reader.Close())
		info, err := New(storage).Stat("report.txt")
		require.NoError(t, err)
		return string(content), info.Size()
	}

	for name, flush := range map[string]func(File) error{"Close": File.Close, "Sync": File.Sync} {
		t.Run(name+" at the same time", func(t *testing.T) {
			storage := &metadataHookStorage{Storage: memory.New()}
			one, two := open(t, storage, first), open(t, storage, second)
			storage.beforeMetadata = func() { assert.NoError(t, flush(two)) }
			require.NoError(t, flush(one))
			require.Nil(t, storage.beforeMetadata, "the second flush did not run")

			content, size := stored(t, storage)
			assert.Equal(t, second, content)
			assert.Equal(t, int64(len(first)), size)
		})
		t.Run(name+" one after the other", func(t *testing.T) {
			storage := memory.New()
			one, two := open(t, storage, first), open(t, storage, second)
			require.NoError(t, flush(one))
			require.NoError(t, flush(two))

			content, size := stored(t, storage)
			assert.Equal(t, second, content)
			assert.Equal(t, int64(len(second)), size)
		})
	}

	for path, advice := range map[string]string{
		"../../docs/storagefs/README.md":       "Flush one handle of a path at a time",
		"../../docs/storagefs/architecture.md": "The caller flushes one handle of a path at a time",
	} {
		guide, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(guide), advice, path)
		assert.NotContains(t, string(guide), "the last one to flush wins", path)
	}
}

func newLocalTreeStorage(t *testing.T) common.Storage {
	t.Helper()
	storage := local.New()
	require.NoError(t, storage.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	return storage
}

// TestReadmeRemoveTree_KeepsARegularFile gives the function the name of a file:
// it answers an error and Stat still reports what the file was stored with.
func TestReadmeRemoveTree_KeepsARegularFile(t *testing.T) {
	for name, storage := range map[string]common.Storage{"memory": memory.New(), "local": newLocalTreeStorage(t)} {
		t.Run(name, func(t *testing.T) {
			writeTreeFile(t, storage, "logs", "content")

			assert.Error(t, removeTree(t.Context(), storage, "logs"))

			info, err := New(storage).Stat("logs")
			require.NoError(t, err)
			assert.Equal(t, int64(len("content")), info.Size())
			assert.Equal(t, os.FileMode(0o600), info.Mode())
		})
	}
}

// TestReadmeRemoveTree_KeepsARawObjectBesideTheDirectory has an object at the
// name of the directory that was not stored through StorageFS, so no metadata
// tells that it is a file. The function answers an error and keeps both objects.
func TestReadmeRemoveTree_KeepsARawObjectBesideTheDirectory(t *testing.T) {
	storage := memory.New()
	for _, key := range []string{"logs", "logs/a"} {
		require.NoError(t, storage.PutWithContext(t.Context(), key, strings.NewReader("content")))
	}

	require.ErrorContains(t, removeTree(t.Context(), storage, "logs"), `"logs" is a regular file`)
	assert.ElementsMatch(t, []string{"logs", "logs/a"}, storedKeys(t, storage))
}

// TestReadmeRemoveTree_KeepsAllWhenTheRecordIsUnreadable shows that the check
// of the record comes before the first deletion.
func TestReadmeRemoveTree_KeepsAllWhenTheRecordIsUnreadable(t *testing.T) {
	storage := newTreeStorage(t)
	require.NoError(t, storage.PutWithContext(t.Context(), ".meta/logs", strings.NewReader("x")))
	before := storedKeys(t, storage)
	assert.Error(t, removeTree(t.Context(), storage, "logs"))
	assert.ElementsMatch(t, before, storedKeys(t, storage))
}

// TestReadmeRemoveTree_LocalWithoutMkdir deletes a directory that has no
// metadata of its own. On the local backend .meta/logs is then a directory on
// the disk, which Exists reports and no read can decode.
func TestReadmeRemoveTree_LocalWithoutMkdir(t *testing.T) {
	storage := newLocalTreeStorage(t)
	writeTreeFile(t, storage, "logs/a.txt", "a")
	writeTreeFile(t, storage, "logs/old/b.txt", "b")
	writeTreeFile(t, storage, "logs-old/c.txt", "c")

	require.NoError(t, removeTree(t.Context(), storage, "logs"))
	assert.ElementsMatch(t, []string{"logs-old/c.txt", ".meta/logs-old/c.txt"}, storedKeys(t, storage))
}
