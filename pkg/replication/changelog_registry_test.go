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

package replication

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A list of policies that is damaged but still valid JSON, or that holds a
// damaged id, is not taken for a list without the policies it has lost. Nobody
// gets events or acknowledges one, and the log is not rotated.
func TestDamagedPolicies(t *testing.T) {
	for _, damaged := range []string{"null", "null\n", `["q",null]`, "[\"q\xff\"]", `{"q":true}`, `"q"`, ""} {
		t.Run(damaged, func(t *testing.T) {
			cl, path := openLogWith(t, lineA+"\n", 1)
			require.NoError(t, os.WriteFile(path+".policy", []byte(damaged), 0o600))

			_, err := cl.GetUnprocessed("p")
			require.ErrorContains(t, err, cl.policiesPath())
			require.ErrorContains(t, cl.MarkProcessed("a", "p"), cl.policiesPath())
			assertContent(t, path, lineA+"\n")
			assertContent(t, path+".policy", damaged)
			assert.Empty(t, backupsOf(t, path))
		})
	}
}

// A log from a version without the list of policies is also rotated when the
// policy that resumes first is the one that its events name. The policies found
// in the events are stored, whoever comes first.
func TestUpgradeStoresPoliciesInEvents(t *testing.T) {
	first := strings.Replace(lineA, "{}", `{"q":true}`, 1)
	log := first + "\n" + lineB + "\n"

	t.Run("only policy", func(t *testing.T) {
		cl, path := openLogWith(t, log, 1)
		assert.Equal(t, []string{"b"}, pendingKeys(t, cl, "q"))
		assertContent(t, path+".policy", `["q"]`+"\n")
		require.NoError(t, cl.MarkProcessed("b", "q"))
		assert.Len(t, backupsOf(t, path), 1)
	})
	t.Run("acknowledges first", func(t *testing.T) {
		cl, path := openLogWith(t, log, 1)
		require.NoError(t, cl.MarkProcessed("b", "q"))
		assertContent(t, path+".policy", `["q"]`+"\n")
		assert.Len(t, backupsOf(t, path), 1)
	})
	t.Run("another policy", func(t *testing.T) {
		both := strings.Replace(lineB, "{}", `{"p":true}`, 1)
		cl, path := openLogWith(t, first+"\n"+both+"\n", 1)
		require.NoError(t, cl.MarkProcessed("b", "q"))
		assertContent(t, path+".policy", `["q","p"]`+"\n")
		assert.Empty(t, backupsOf(t, path))
		require.NoError(t, cl.MarkProcessed("a", "p"))
		assert.Len(t, backupsOf(t, path), 1)
	})
}

// A policy is registered only when its name in the list is durable. When the
// directory cannot be synced after the rename, each further try fails too, in
// this change log and in another one, until the sync works. From then on the
// change log does not sync the directory again for the same list.
func TestPolicyRegistrationDurable(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	other := openLog(t, path, 1<<20)
	failed := errors.New("sync failed")
	result, synced := failed, 0
	setSyncDir(t, func(dir string) error {
		synced++
		assert.Equal(t, filepath.Dir(cl.filePath), dir)
		assertContent(t, path+".policy", `["p"]`+"\n")
		return result
	})

	for _, try := range []*JSONLChangeLog{cl, cl, other} {
		_, err := try.GetUnprocessed("p")
		require.ErrorIs(t, err, failed)
	}
	require.ErrorIs(t, cl.MarkProcessed("a", "p"), failed)
	assertContent(t, path, lineA+"\n")

	result = nil
	for _, try := range []*JSONLChangeLog{cl, other} {
		synced = 0
		assert.Equal(t, []string{"a"}, pendingKeys(t, try, "p"))
		assert.Equal(t, []string{"a"}, pendingKeys(t, try, "p"))
		assert.Equal(t, 1, synced)
	}
}

// An absolute path in which ".." follows a symbolic link names a log beside the
// directory that the link names. The files of the log are made there, and that
// directory is synced before the cut-off line leaves the log.
func TestChangeLogAbsolutePathThroughLink(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		captureLog(t)
		linkDir, logDir := t.TempDir(), t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(logDir, "sub"), 0o700))
		link := filepath.Join(linkDir, "link")
		if err := os.Symlink(filepath.Join(logDir, "sub"), link); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
		path := filepath.Join(logDir, "changes.jsonl")
		content := lineA + "\n" + cutLine
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		separator := string(filepath.Separator)
		given := link + separator + ".." + separator + "changes.jsonl"
		if _, err := os.Stat(given); err != nil {
			t.Skipf("the system does not follow the link first: %v", err)
		}
		cl, err := newJSONLChangeLog(given, 1<<20, closeIdle)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cl.Close() })

		synced := 0
		setSyncDir(t, func(dir string) error {
			synced++
			want, err := os.Stat(logDir)
			require.NoError(t, err)
			got, err := os.Stat(dir)
			require.NoError(t, err)
			assert.True(t, os.SameFile(want, got), dir)
			assertContent(t, path, content)
			return nil
		})
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
		assert.Equal(t, 1, synced)
		assertContent(t, path+".partial", cutLine+"\n")

		setSyncDir(t, func(string) error { return nil })
		require.NoError(t, cl.MarkProcessed("a", "p"))
		assert.Equal(t, []string{"b"}, pendingKeys(t, cl, "p"))
		require.NoError(t, cl.Rotate())
		assert.Len(t, backupsOf(t, path), 1)
		assert.FileExists(t, path+".policy")
		assert.FileExists(t, path+".lock")
		files, err := os.ReadDir(linkDir)
		require.NoError(t, err)
		assert.Len(t, files, 1)
	})
}
