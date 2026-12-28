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
	"fmt"
	iofs "io/fs"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// removeTree deletes the directory dir and everything in it.
// dir is a clean relative path such as "logs" or "path/to/dir". The function
// refuses every other path, and ".meta" with all paths under it, before it
// lists or deletes anything.
func removeTree(ctx context.Context, storage common.Storage, dir string) error {
	if !iofs.ValidPath(dir) || dir == "." {
		return fmt.Errorf("directory %q is not a clean relative path", dir)
	}
	if dir == ".meta" || strings.HasPrefix(dir, ".meta/") {
		return fmt.Errorf("directory %q holds the metadata of the filesystem", dir)
	}

	for _, prefix := range []string{dir + "/", ".meta/" + dir + "/"} {
		// Collect the keys of all pages first, then delete
		var keys []string
		opts := &common.ListOptions{Prefix: prefix}
		for {
			page, err := storage.ListWithOptions(ctx, opts)
			if err != nil {
				return err
			}
			for _, object := range page.Objects {
				keys = append(keys, object.Key)
			}
			if page.NextToken == "" {
				break
			}
			opts.ContinueFrom = page.NextToken
		}
		for _, key := range keys {
			if err := storage.DeleteWithContext(ctx, key); err != nil {
				return err
			}
		}
	}

	// The directory has its own metadata only when Mkdir or MkdirAll created it
	exists, err := storage.Exists(ctx, ".meta/"+dir)
	if err != nil || !exists {
		return err
	}
	return storage.DeleteWithContext(ctx, ".meta/"+dir)
}

// TestReadmeRemoveTree_IsThisCode keeps the example in the guide and the function
// tested here the same.
func TestReadmeRemoveTree_IsThisCode(t *testing.T) {
	source, err := os.ReadFile("readme_test.go")
	require.NoError(t, err)
	_, code, found := strings.Cut(string(source), "\nfunc removeTree(")
	require.True(t, found)
	code, _, found = strings.Cut(code, "\n}\n")
	require.True(t, found)

	guide, err := os.ReadFile("../../docs/storagefs/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "\nfunc removeTree("+strings.ReplaceAll(code, "\t", "    ")+"\n}\n")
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
		require.NoError(t, storage.PutWithContext(t.Context(), key, strings.NewReader("x")))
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
	for _, dir := range []string{".meta", ".meta/logs", ".meta/logs/old", "", ".", "..", "/logs", "logs/", "logs/../.meta", "./.meta"} {
		assert.NotPanics(t, func() {
			assert.Error(t, removeTree(t.Context(), noCallStorage{}, dir), "directory %q", dir)
		}, "directory %q", dir)
	}
}
