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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// linkInto makes symbolic links, given as name and target, below a directory.
func linkInto(t *testing.T, dir string, links ...[2]string) {
	t.Helper()
	for _, link := range links {
		if err := os.Symlink(filepath.FromSlash(link[1]), filepath.Join(dir, filepath.FromSlash(link[0]))); err != nil {
			t.Skipf("no symbolic link: %v", err)
		}
	}
}

// A walk does not follow a link to a directory, so a change below one is recorded
// under the directory that the link leads to.
func TestChangeLogRecordsNameBehindLink(t *testing.T) {
	const key, listed = "alias/x", "reports/x"
	eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
		store, changes := newRecordedStore(t)
		require.NoError(t, os.Mkdir(filepath.Join(store.path, "reports"), 0o750))
		linkInto(t, store.path, [2]string{"alias", "reports"})

		require.NoError(t, write(store, key, newContent))
		keys, err := store.List("reports/")
		require.NoError(t, err)
		assert.Equal(t, []string{listed}, keys)
		require.NoError(t, store.Delete(key))
		assert.Equal(t, []string{"put " + listed, "delete " + listed}, recordedChanges(changes))
	})
}

// A delete removes the directories that it leaves empty, but never a link to one.
func TestDeleteKeepsLinkToDirectory(t *testing.T) {
	for _, test := range []struct{ name, key, gone string }{
		{"object below the link", "alias/x", ""},
		{"directory below the link", "alias/2026/x", "reports/2026"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := newRecordedStore(t)
			require.NoError(t, os.Mkdir(filepath.Join(store.path, "reports"), 0o750))
			linkInto(t, store.path, [2]string{"alias", "reports"})
			require.NoError(t, store.Put(test.key, strings.NewReader(oldContent)))

			require.NoError(t, store.Delete(test.key))
			target, err := os.Readlink(filepath.Join(store.path, "alias"))
			require.NoError(t, err)
			assert.Equal(t, "reports", target)
			assert.DirExists(t, filepath.Join(store.path, "reports"))
			if test.gone != "" {
				assert.NoDirExists(t, filepath.Join(store.path, filepath.FromSlash(test.gone)))
			}
			require.NoError(t, store.Put(test.key, strings.NewReader(newContent)))
			requireContent(t, store, test.key, newContent)
		})
	}
}

// A delete opens the directory that a link leads to, and the link then leads to another
// one. The change log names the object that is gone.
func TestDeleteBehindMovedLinkRecordsWhatItRemoved(t *testing.T) {
	store, changes := newRecordedStore(t)
	require.NoError(t, store.Put("a/item", strings.NewReader(oldContent)))
	require.NoError(t, store.Put("b/item", strings.NewReader(newContent)))
	linkInto(t, store.path, [2]string{"alias", "a"})

	original := openLockFile
	t.Cleanup(func() { openLockFile = original })
	openLockFile = func(dir *os.Root, name string) (*os.File, error) {
		openLockFile = original
		assert.NoError(t, os.Remove(filepath.Join(store.path, "alias")))
		linkInto(t, store.path, [2]string{"alias", "b"})
		return original(dir, name)
	}
	require.NoError(t, store.Delete("alias/item"))

	assert.Equal(t, []string{"put a/item", "put b/item", "delete b/item"}, recordedChanges(changes))
	assert.NoFileExists(t, filepath.Join(store.path, "b", "item"))
	requireContent(t, store, "a/item", oldContent)
}

// A delete ends with an error, and removes and records nothing, when the link leads to
// another directory at each attempt.
func TestDeleteBehindMovingLinkEnds(t *testing.T) {
	store, changes := newRecordedStore(t)
	require.NoError(t, store.Put("a/item", strings.NewReader(oldContent)))
	require.NoError(t, store.Put("b/item", strings.NewReader(newContent)))
	linkInto(t, store.path, [2]string{"alias", "a"})

	original, next, after := openLockFile, "b", "a"
	t.Cleanup(func() { openLockFile = original })
	openLockFile = func(dir *os.Root, name string) (*os.File, error) {
		assert.NoError(t, os.Remove(filepath.Join(store.path, "alias")))
		linkInto(t, store.path, [2]string{"alias", next})
		next, after = after, next
		return original(dir, name)
	}
	require.ErrorIs(t, store.Delete("alias/item"), errDirectoryReplaced)

	assert.Equal(t, []string{"put a/item", "put b/item"}, recordedChanges(changes))
	requireContent(t, store, "a/item", oldContent)
	requireContent(t, store, "b/item", newContent)
}

func TestListedKeyBehindLinks(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "reports", "2026"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "reports", "a"), nil, 0o600))
	linkInto(t, dir,
		[2]string{"alias", "reports"},
		[2]string{"chain", "alias/2026"},
		[2]string{"reports/2026/up", "../../alias"},
		[2]string{"reports/file", "a"},
		[2]string{"loop", "loop"},
		[2]string{"outside", "../elsewhere"},
		[2]string{"absolute", filepath.ToSlash(dir)},
	)
	disk := openTestRoot(t, dir).FS()

	for _, test := range []struct{ key, want string }{
		{"alias/a", "reports/a"},
		{"alias/missing/b", "reports/missing/b"},
		{"chain/b", "reports/2026/b"},
		{"chain/up/2026/b", "reports/2026/b"},
		{"alias/file", "reports/file"},
		{"alias", "alias"},
	} {
		got, err := listedKey(disk, test.key)
		require.NoError(t, err, test.key)
		assert.Equal(t, test.want, got, test.key)
	}
	for key, want := range map[string]error{
		"loop/a":     errTooManyLinks,
		"outside/a":  errLinkOutside,
		"absolute/a": errLinkOutside,
	} {
		_, err := listedKey(disk, key)
		assert.ErrorIs(t, err, want, key)
	}

	got, err := listedKey(foldingDisk{FS: disk}, strings.ToUpper("alias/a"))
	require.NoError(t, err)
	assert.Equal(t, "reports/a", got)
}
