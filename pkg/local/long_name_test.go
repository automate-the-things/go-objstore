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

// longestName returns the longest name that the file system of dir takes for a file.
func longestName(t *testing.T, dir string) string {
	t.Helper()
	for length := 1024; length > 0; length-- {
		name := strings.Repeat("n", length)
		if os.WriteFile(filepath.Join(dir, name), nil, 0600) == nil {
			require.NoError(t, os.Remove(filepath.Join(dir, name)))
			return name
		}
	}
	t.Fatal("the file system takes no name")
	return ""
}

// An object that another program has made can have every name that the file system
// takes. A delete removes it, and leaves nothing.
func TestDeleteOfLongNames(t *testing.T) {
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent")
	store.SetAtRestEncrypterFactory(nil)
	longest := longestName(t, dir)
	for cut := range len(metadataSuffix) + 2 {
		name := longest[cut:]
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("bare"), 0600))
		require.NoError(t, store.Delete(name), len(name))
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Empty(t, entries, len(name))
	}
}

// A change of an object with the longest name waits for the process that has its lock,
// also when that has spelled the name in another way. The lock file is no key and no
// object.
func TestLongNameHasOneLock(t *testing.T) {
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent")
	name := longestName(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("bare"), 0600))

	root := openTestRoot(t, dir)
	lock := lockName(fittingBase(root, strings.ToUpper(name)))
	require.Error(t, common.ValidateKey(lock))
	require.True(t, isLockName(lock))
	release, err := holdLockFile(t.Context(), root, lock)
	require.NoError(t, err)
	keys, err := store.List("")
	require.NoError(t, err)
	require.Equal(t, []string{name}, keys)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, store.DeleteWithContext(ctx, name), context.DeadlineExceeded)
	require.FileExists(t, filepath.Join(dir, name))
	release()
	require.NoError(t, store.Delete(name))
	requireNoTurns(t)
}

// Names with the same start and the same length have different locks.
func TestLongNamesHaveTheirOwnLocks(t *testing.T) {
	dir := t.TempDir()
	root := openTestRoot(t, dir)
	name := longestName(t, dir)
	other := name[1:] + "o"
	require.NotEqual(t, fittingBase(root, name), fittingBase(root, other))
	require.False(t, isOneName(root, name, other))
	require.True(t, isOneName(root, name, name))
}

// The name of a lock file is the one of the object for as long as the file system takes
// it. Two spellings of one name have the same lock, also when only one of them fits.
func TestFittingBase(t *testing.T) {
	dir := t.TempDir()
	root := openTestRoot(t, dir)
	longest := longestName(t, dir)
	fits := longest[len(lockName("")):]
	for _, name := range []string{"a", "A", "short.txt", fits} {
		assert.Equal(t, name, fittingBase(root, name))
	}
	for cut := range len(lockName("")) {
		assert.Len(t, fittingBase(root, longest[cut:]), digestBaseLength, cut)
	}
	composed := fits[len("\u00e9"):] + "\u00e9"
	decomposed := fits[len("\u00e9"):] + "e\u0301"
	assert.Equal(t, fittingBase(root, composed), fittingBase(root, decomposed))
}

// Writers of one object whose name is the longest that can have metadata wait for each
// other. A put with a longer name fails and leaves the object that is there as it is.
func TestTwoWritersOfLongName(t *testing.T) {
	dir := t.TempDir()
	stores := []*Local{sharedStore(t, dir, "parent"), sharedStore(t, dir, "parent")}
	longest := longestName(t, dir)
	write := func(name string) []error {
		errs := make([]error, len(stores))
		var wait sync.WaitGroup
		for i, store := range stores {
			wait.Go(func() {
				for range 10 {
					if errs[i] = store.Put(name, strings.NewReader("new")); errs[i] != nil {
						return
					}
				}
			})
		}
		wait.Wait()
		return errs
	}

	name := longest[len(metadataSuffix):]
	for _, err := range write(name) {
		require.NoError(t, err)
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2, "only the body and its metadata stay")
	require.NoError(t, stores[0].Delete(name))

	for cut := range len(metadataSuffix) {
		name := longest[cut:]
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("bare"), 0600))
		for _, err := range write(name) {
			require.Error(t, err, len(name))
		}
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "bare", string(content), len(name))
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1, len(name))
		require.NoError(t, os.Remove(path))
	}
}
