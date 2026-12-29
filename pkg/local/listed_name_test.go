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
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var errUnreadable = errors.New("the directory cannot be read")

// foldingDisk presents the files of a directory as a disk that ignores case and
// has stored every name in lower case.
type foldingDisk struct {
	fs.FS
	readErr error
}

type lowerCaseEntry struct{ fs.DirEntry }

func (e lowerCaseEntry) Name() string { return strings.ToLower(e.DirEntry.Name()) }

// stored returns the name that the test disk has for a name in any case.
func (d foldingDisk) stored(name string) (string, error) {
	found := "."
	if name == found {
		return found, nil
	}
	for base := range strings.SplitSeq(name, "/") {
		entries, err := fs.ReadDir(d.FS, found)
		if err != nil {
			return "", err
		}
		next := ""
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), base) {
				next = entry.Name()
			}
		}
		if next == "" {
			return "", fs.ErrNotExist
		}
		found = path.Join(found, next)
	}
	return found, nil
}

func (d foldingDisk) Lstat(name string) (fs.FileInfo, error) {
	stored, err := d.stored(name)
	if err != nil {
		return nil, err
	}
	return fs.Lstat(d.FS, stored)
}

func (d foldingDisk) ReadLink(name string) (string, error) {
	stored, err := d.stored(name)
	if err != nil {
		return "", err
	}
	return fs.ReadLink(d.FS, stored)
}

func (d foldingDisk) ReadDir(name string) ([]fs.DirEntry, error) {
	if d.readErr != nil {
		return nil, d.readErr
	}
	stored, err := d.stored(name)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(d.FS, stored)
	for i, entry := range entries {
		entries[i] = lowerCaseEntry{entry}
	}
	return entries, err
}

// respectingDisk is a disk that respects case and whose directories nobody may read.
type respectingDisk struct{ fstest.MapFS }

func (respectingDisk) ReadDir(string) ([]fs.DirEntry, error) { return nil, errUnreadable }

// newFoldingStore returns a store with a change log on a disk that ignores case.
func newFoldingStore(t *testing.T, readErr error) (*Local, *mockChangeLog) {
	t.Helper()
	store, ok := New().(*Local)
	require.True(t, ok)
	require.NoError(t, store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	t.Cleanup(store.Close)
	store.names = func(root *os.Root) fs.FS { return foldingDisk{FS: root.FS(), readErr: readErr} }
	changes := newMockChangeLog()
	store.SetChangeLog(changes)
	return store, changes
}

// Every change of an object is recorded under the name that a listing returns, so
// that the source prefix of a replication policy selects it. A delete finds that
// name before it removes the object and its directories.
func TestChangeLogRecordsListedName(t *testing.T) {
	const key, listed = "REPORTS/Quarter/A", "reports/quarter/a"
	store, changes := newFoldingStore(t, nil)

	require.NoError(t, store.Put(key, strings.NewReader("put")))
	id, err := store.InitiateMultipartUpload(t.Context(), key, nil)
	require.NoError(t, err)
	part, err := store.UploadPart(t.Context(), key, id, 1, strings.NewReader("upload"), 6)
	require.NoError(t, err)
	require.NoError(t, store.CompleteMultipartUpload(t.Context(), key, id,
		[]common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}))
	require.NoError(t, store.Delete(key))

	var recorded []string
	for _, event := range changes.getEvents() {
		recorded = append(recorded, event.Operation+" "+event.Key)
	}
	assert.Equal(t, []string{"put " + listed, "put " + listed, "delete " + listed}, recorded)
}

// A delete whose change cannot be recorded under the listed name removes nothing.
func TestDeleteKeepsObjectWithoutListedName(t *testing.T) {
	store, changes := newFoldingStore(t, errUnreadable)
	target := filepath.Join(store.path, "REPORTS", "a")
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
	require.NoError(t, os.WriteFile(target, []byte("content"), 0o600))

	require.ErrorIs(t, store.Delete("REPORTS/a"), errUnreadable)
	assert.FileExists(t, target)
	assert.Empty(t, changes.getEvents())
}

func TestListedKey(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "reports", "2026"), 0o750))
	for _, name := range []string{"reports/a", "reports/2026/été"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), nil, 0o600))
	}
	folding := foldingDisk{FS: openTestRoot(t, dir).FS()}
	respecting := respectingDisk{fstest.MapFS{"reports/a": {}, "REPORTS/a": {}, "logs/a": {}}}

	for _, test := range []struct {
		name      string
		disk      fs.FS
		key, want string
	}{
		{"another case", folding, "Reports/A", "reports/a"},
		{"another case of a letter outside ASCII", folding, "reports/2026/ÉTÉ", "reports/2026/été"},
		{"the listed name", folding, "reports/a", "reports/a"},
		{"another path to the listed name", folding, "./reports//a", "./reports//a"},
		{"another path in another case", folding, "./REPORTS/./a", "reports/a"},
		{"no such object", folding, "REPORTS/b", "reports/b"},
		{"a disk that respects case is not read", respecting, "./logs/a", "./logs/a"},
		{"two directories that differ in case", respecting, "REPORTS/a", "REPORTS/a"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := listedKey(test.disk, test.key)
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

// Two links to one file have two names on a disk that respects case. Each keeps its own.
func TestListedKeyOfHardLink(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a"), nil, 0o600))
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "A")); err != nil {
		t.Skipf("no second link: %v", err)
	}
	for _, key := range []string{"a", "A"} {
		got, err := listedKey(openTestRoot(t, dir).FS(), key)
		require.NoError(t, err)
		assert.Equal(t, key, got)
	}
}

// normalizingDisk presents the files of a directory as a disk that respects case
// and takes the Unicode forms of a name for one name. It lists the stored form, or
// the decomposed one when decomposes is set.
type normalizingDisk struct {
	fs.FS
	decomposes bool
}

type decomposedEntry struct{ fs.DirEntry }

func (e decomposedEntry) Name() string { return norm.NFD.String(e.DirEntry.Name()) }

// stored returns the name that the test disk has for a name in any Unicode form.
func (d normalizingDisk) stored(name string) (string, error) {
	found := "."
	if name == found {
		return found, nil
	}
	for base := range strings.SplitSeq(name, "/") {
		entries, err := fs.ReadDir(d.FS, found)
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(entries, func(entry fs.DirEntry) bool {
			return norm.NFD.String(entry.Name()) == norm.NFD.String(base)
		})
		if i < 0 {
			return "", fs.ErrNotExist
		}
		found = path.Join(found, entries[i].Name())
	}
	return found, nil
}

func (d normalizingDisk) Lstat(name string) (fs.FileInfo, error) {
	stored, err := d.stored(name)
	if err != nil {
		return nil, err
	}
	return fs.Lstat(d.FS, stored)
}

func (d normalizingDisk) ReadLink(name string) (string, error) {
	stored, err := d.stored(name)
	if err != nil {
		return "", err
	}
	return fs.ReadLink(d.FS, stored)
}

func (d normalizingDisk) ReadDir(name string) ([]fs.DirEntry, error) {
	stored, err := d.stored(name)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(d.FS, stored)
	if d.decomposes {
		for i, entry := range entries {
			entries[i] = decomposedEntry{entry}
		}
	}
	return entries, err
}

const (
	hangul           = "\uac00"       // composed
	hangulDecomposed = "\u1100\u1161" // the same syllable
	ideograph        = "\u8c48"
	ideographAlias   = "\uf900" // the compatibility form of ideograph
	accented         = "\u00e9"
	accentedParts    = "e\u0301"
	accentedUpper    = "E\u0301"
)

// The change log has the name of the disk for a key in another Unicode form, also
// when the name has no letter with two cases.
func TestChangeLogRecordsListedUnicodeForm(t *testing.T) {
	store, changes := newFoldingStore(t, nil)
	store.names = func(root *os.Root) fs.FS { return normalizingDisk{FS: root.FS(), decomposes: true} }

	require.NoError(t, store.Put(hangul+"/1", strings.NewReader("put")))
	require.NoError(t, store.Delete(hangul+"/1"))

	var recorded []string
	for _, event := range changes.getEvents() {
		recorded = append(recorded, event.Operation+" "+event.Key)
	}
	assert.Equal(t, []string{"put " + hangulDecomposed + "/1", "delete " + hangulDecomposed + "/1"}, recorded)
}

// storeFiles creates empty files below a new directory and returns the directory.
func storeFiles(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		target := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
		require.NoError(t, os.WriteFile(target, nil, 0o600))
	}
	return dir
}

func TestListedKeyInUnicodeForms(t *testing.T) {
	for _, test := range []struct {
		name              string
		stored, key, want string
	}{
		{"a composed key", hangulDecomposed + "/1", hangul + "/1", hangulDecomposed + "/1"},
		{"a decomposed key", hangul + "/1", hangulDecomposed + "/1", hangul + "/1"},
		{"a letter with two cases", accentedParts, accented, accentedParts},
		{"a mixed name", hangul + hangulDecomposed, hangul + hangul, hangul + hangulDecomposed},
		{"a letter with two encodings", ideographAlias, ideograph, ideographAlias},
		{"the listed name", hangul, hangul, hangul},
		{"another case is another name", accentedParts, "\u00c9", "\u00c9"},
	} {
		t.Run(test.name, func(t *testing.T) {
			disk := normalizingDisk{FS: openTestRoot(t, storeFiles(t, test.stored)).FS()}
			got, err := listedKey(disk, test.key)
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

// Of two links to one file, the one that differs only in its Unicode form is the
// listed name.
func TestListedKeyPrefersUnicodeForm(t *testing.T) {
	dir := storeFiles(t, accentedUpper)
	if err := os.Link(filepath.Join(dir, accentedUpper), filepath.Join(dir, accentedParts)); err != nil {
		t.Skipf("no second link: %v", err)
	}
	got, err := listedKey(normalizingDisk{FS: openTestRoot(t, dir).FS()}, accented)
	require.NoError(t, err)
	assert.Equal(t, accentedParts, got)
}

// A disk that keeps the Unicode forms apart is not read, and a name that is too
// long in another form keeps its spelling.
func TestListedKeyKeepsUnicodeForm(t *testing.T) {
	disk := respectingDisk{fstest.MapFS{hangul + "/1": {}, hangulDecomposed + "/1": {}, ideograph + "/1": {}}}
	for _, key := range []string{hangul + "/1", hangulDecomposed + "/1", ideograph + "/1"} {
		got, err := listedKey(disk, key)
		require.NoError(t, err)
		assert.Equal(t, key, got)
	}

	long := strings.Repeat(hangul, 80)
	got, err := listedKey(openTestRoot(t, storeFiles(t, long)).FS(), long)
	require.NoError(t, err)
	assert.Equal(t, long, got)
}
