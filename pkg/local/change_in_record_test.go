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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// changeFunc is a change log that calls a function for each change.
type changeFunc func(event ChangeEvent) error

func (f changeFunc) RecordChange(event ChangeEvent) error { return f(event) }

// putBoth puts dir/a with the first store and dir/b with the second one at the same time,
// and returns what each put returned.
func putBoth(t *testing.T, first, second *Local) (errA, errB error) {
	t.Helper()
	require.NoError(t, requireEnds(t, func() error {
		var puts sync.WaitGroup
		puts.Go(func() { errA = first.Put("dir/a", strings.NewReader(newContent)) })
		puts.Go(func() { errB = second.Put("dir/b", strings.NewReader(newContent)) })
		puts.Wait()
		return nil
	}))
	return errA, errB
}

// Two changes are recorded at the same time, and the change log of each changes the
// object of the other. Both end: the store refuses what the change logs want to change.
func TestConcurrentChangeLogsEnd(t *testing.T) {
	for name, single := range map[string]bool{"lock files": false, "single process": true} {
		t.Run(name, func(t *testing.T) {
			store := sharedStore(t, t.TempDir(), "key")
			plain := sharedStore(t, store.path, "key")
			store.singleProcess, plain.singleProcess = single, single
			var both sync.WaitGroup
			both.Add(2)
			store.SetChangeLog(changeFunc(func(event ChangeEvent) error {
				both.Done()
				both.Wait()
				next := map[string]string{"dir/a": "dir/b", "dir/b": "dir/a"}[event.Key]
				return plain.Put(next, strings.NewReader(oldContent))
			}))
			errA, errB := putBoth(t, store, store)
			require.ErrorIs(t, errA, errChangeInRecord)
			require.ErrorIs(t, errB, errChangeInRecord)
			requireContent(t, plain, "dir/a", newContent)
			requireContent(t, plain, "dir/b", newContent)
			requireNoTurns(t)
		})
	}
}

// The same with two stores in different directories: each change log changes the object
// that the other store records.
func TestConcurrentChangeLogsOfTwoStoresEnd(t *testing.T) {
	first, second := sharedStore(t, t.TempDir(), "key"), sharedStore(t, t.TempDir(), "key")
	plainFirst, plainSecond := sharedStore(t, first.path, "key"), sharedStore(t, second.path, "key")
	var both sync.WaitGroup
	both.Add(2)
	meet := func(change func() error) changeFunc {
		return func(ChangeEvent) error {
			both.Done()
			both.Wait()
			return change()
		}
	}
	first.SetChangeLog(meet(func() error { return plainSecond.Put("dir/b", strings.NewReader(oldContent)) }))
	second.SetChangeLog(meet(func() error { return plainFirst.Put("dir/a", strings.NewReader(oldContent)) }))
	errA, errB := putBoth(t, first, second)
	require.ErrorIs(t, errors.Join(errA, errB), errChangeInRecord)
	requireNoTurns(t)
}

// A change log cannot change an object below the directory of its store, whatever handle
// it uses. The object stays as it is, and so does everything else in the directory.
func TestChangeLogChangesNothing(t *testing.T) {
	const kept = "dir/sub/kept"
	base := t.TempDir()
	store := sharedStore(t, filepath.Join(base, "store"), "key")
	link := filepath.Join(base, "link")
	if err := os.Symlink("store", link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	handles := map[string]struct {
		handle *Local
		key    string
	}{
		"same handle":      {store, kept},
		"other handle":     {sharedStore(t, store.path, "key"), kept},
		"directory above":  {sharedStore(t, base, "key"), "store/" + kept},
		"directory below":  {sharedStore(t, filepath.Join(store.path, "dir"), "key"), "sub/kept"},
		"link to it":       {sharedStore(t, link, "key"), kept},
		"link in its path": {sharedStore(t, base, "key"), "link/" + kept},
	}
	changes := map[string]func(l *Local, key string) error{
		"put":    func(l *Local, key string) error { return l.Put(key, strings.NewReader(oldContent)) },
		"delete": func(l *Local, key string) error { return l.Delete(key) },
		"metadata": func(l *Local, key string) error {
			return l.UpdateMetadata(t.Context(), key, &common.Metadata{ContentType: "text/plain"})
		},
	}
	require.NoError(t, store.Put(kept, strings.NewReader(newContent)))
	for name, use := range handles {
		for operation, change := range changes {
			t.Run(name+" "+operation, func(t *testing.T) {
				before, err := store.GetMetadata(t.Context(), kept)
				require.NoError(t, err)
				store.SetChangeLog(changeFunc(func(ChangeEvent) error { return change(use.handle, use.key) }))
				defer store.SetChangeLog(nil)
				err = requireEnds(t, func() error { return store.Put("dir/a", strings.NewReader(newContent)) })
				require.ErrorIs(t, err, errChangeInRecord)
				requireContent(t, store, kept, newContent)
				after, err := store.GetMetadata(t.Context(), kept)
				require.NoError(t, err)
				require.Equal(t, before, after)
				entries, err := os.ReadDir(filepath.Join(store.path, "dir", "sub"))
				require.NoError(t, err)
				require.Len(t, entries, 2, "the object and its metadata")
				requireNoTurns(t)
			})
		}
	}
}

// A change log can keep its records as objects of a store in another directory.
func TestChangeLogChangesOtherDirectory(t *testing.T) {
	base := t.TempDir()
	store, records := sharedStore(t, filepath.Join(base, "store"), "key"), sharedStore(t, filepath.Join(base, "records"), "key")
	store.SetChangeLog(changeFunc(func(event ChangeEvent) error {
		return records.Put(event.Operation+"/"+event.Key, strings.NewReader(event.Key))
	}))
	require.NoError(t, store.Put("dir/a", strings.NewReader(newContent)))
	require.NoError(t, store.Delete("dir/a"))
	requireContent(t, records, "put/dir/a", "dir/a")
	requireContent(t, records, "delete/dir/a", "dir/a")
	requireNoTurns(t)
}
