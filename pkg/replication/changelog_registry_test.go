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
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A list of policies that is damaged but still valid JSON, or that holds a
// damaged id, is not taken for a list without the policies it has lost. No sync
// starts with it and the log is not rotated. SetPolicies replaces it.
func TestDamagedPolicies(t *testing.T) {
	marked := strings.Replace(lineA, "{}", `{"p":true}`, 1) + "\n"
	for _, damaged := range []string{"null", "null\n", `["q",null]`, "[\"q\xff\"]", `["q\ud83d"]`, `{"q":true}`, `"q"`, ""} {
		t.Run(damaged, func(t *testing.T) {
			logged := captureLog(t)
			cl, path := openLogWith(t, lineA+"\n", 1)
			require.NoError(t, os.WriteFile(path+".policy", []byte(damaged), 0o600))

			_, err := newChangeLogSync().SyncIncremental(t.Context(), cl)
			require.ErrorContains(t, err, cl.policiesPath())
			assertContent(t, path, lineA+"\n")
			require.NoError(t, cl.MarkProcessed("a", "p"))
			assert.Contains(t, logged.String(), "not rotated")
			assertContent(t, path, marked)
			assertContent(t, path+".policy", damaged)
			assert.Empty(t, backupsOf(t, path))

			require.NoError(t, cl.SetPolicies([]string{"p"}))
			require.NoError(t, cl.MarkProcessed("a", "p"))
			assert.Len(t, backupsOf(t, path), 1)
		})
	}
}

// A log from a version without the list of policies does not say that another
// policy still needs it. The first policy to sync after the upgrade takes the log
// over its maximum size with its acknowledgement. The log moves to a segment, where
// the other one still finds the delete. The same holds for a log that was empty at the
// upgrade.
func TestUpgradeKeepsPendingDelete(t *testing.T) {
	deleteB := strings.Replace(lineB, `"put"`, `"delete"`, 1) + "\n"
	require.Contains(t, deleteB, `"delete"`)
	for name, before := range map[string]string{
		"p in the events": strings.Replace(lineA, "{}", `{"p":true}`, 1) + "\n" + deleteB,
		"new events only": deleteB,
		"empty log":       "",
	} {
		t.Run(name, func(t *testing.T) {
			logged := captureLog(t)
			cl, path := openLogWith(t, before, int64(len(before))+1)
			first, second := newChangeLogSync(), newChangeLogSync()
			second.policy.ID = "q"
			for _, sync := range []changeLogSync{first, second} {
				sync.store("a", "content")
				sync.to.data["b"] = []byte("content")
			}
			if before == "" {
				assert.Empty(t, first.run(t, cl).Errors)
				require.NoError(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "delete"}))
			}

			assert.Equal(t, 1, first.run(t, cl).Deleted)
			assert.Empty(t, backupsOf(t, path))
			assert.NoFileExists(t, path+".policy")
			assert.Equal(t, 1, second.run(t, cl).Deleted)
			assert.NotContains(t, second.to.data, "b")
			assert.FileExists(t, cl.segmentPath(1))
			assert.Contains(t, logged.String(), "has moved to a segment")
		})
	}
}

// After an upgrade the rotation by size begins when all policies are named. It then
// waits for the one that has processed nothing yet.
func TestUpgradeSetPolicies(t *testing.T) {
	cl, path := openLogWith(t, strings.Replace(lineA, "{}", `{"p":true}`, 1)+"\n", 1)
	require.NoError(t, cl.SetPolicies([]string{"p", "q"}))
	require.NoError(t, cl.MarkProcessed("a", "p"))
	assert.Empty(t, backupsOf(t, path))
	require.NoError(t, cl.MarkProcessed("a", "q"))
	assert.Len(t, backupsOf(t, path), 1)
}

// A sync adds its policy to the policies that were named, so the rotation also
// waits for one that was forgotten. The policy begins after the events of the log.
func TestSyncAddsItsPolicy(t *testing.T) {
	logged := captureLog(t)
	cl, path := openLogWith(t, lineA+"\n", 1)
	require.NoError(t, cl.SetPolicies([]string{"q"}))
	sync := newChangeLogSync() // a is not in the source, so a put of it would fail
	result := sync.run(t, cl)
	assert.Zero(t, result.Synced+result.Deleted+result.Failed)
	assert.Contains(t, logged.String(), "it needs a full sync")
	assertContent(t, path+".policy", `["q","p"]`+"\n")
	assert.Equal(t, []string{"a"}, pendingKeys(t, cl, "q"))

	recordKeys(t, cl, "b")
	require.NoError(t, cl.MarkProcessed("a", "q"))
	require.NoError(t, cl.MarkProcessed("b", "q"))
	assert.Empty(t, backupsOf(t, path))
	sync.store("b", "content")
	assert.Equal(t, 1, sync.run(t, cl).Synced)
	assert.Len(t, backupsOf(t, path), 1)
}

// A policy that is added to the list applies no event from before its time: a delete
// among them can be of an object that only its destination has. The full sync brings
// what the source has, and the changes since the policy was named reach it. A policy
// that is in the list already keeps its pending events.
func TestNewPolicyBeginsAfterLog(t *testing.T) {
	for name, maxSize := range map[string]int64{"one file": 1 << 20, "segments": 1} {
		for how, begin := range map[string]func(cl *JSONLChangeLog, added changeLogSync) error{
			"named": func(cl *JSONLChangeLog, _ changeLogSync) error {
				return cl.SetPolicies([]string{"old", "p"})
			},
			"added by its sync": func(cl *JSONLChangeLog, added changeLogSync) error {
				_, err := added.SyncIncremental(t.Context(), cl)
				return err
			},
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				cl, _ := openLogWith(t, "", maxSize)
				require.NoError(t, cl.RecordChange(ChangeEvent{Key: "other", Operation: "delete"}))
				recordKeys(t, cl, "a", "during")
				require.NoError(t, cl.SetPolicies([]string{"old"}))

				added, old := newChangeLogSync(), newChangeLogSync()
				old.policy.ID = "old"
				for _, sync := range []changeLogSync{added, old} {
					sync.store("a", "content")
					sync.store("during", "content")
					sync.to.data["other"] = []byte("not from the source")
				}
				assert.Equal(t, []string{"other", "a", "during"}, pendingKeys(t, cl, "old"), "no list was there")

				require.NoError(t, begin(cl, added))
				assert.Empty(t, pendingKeys(t, cl, "p"))
				result, err := added.SyncAll(t.Context())
				require.NoError(t, err)
				assert.Equal(t, 2, result.Synced)
				require.NoError(t, cl.RecordChange(ChangeEvent{Key: "during", Operation: "delete"}))

				result = added.run(t, cl)
				assert.Equal(t, 1, result.Deleted)
				assert.Empty(t, result.Errors)
				assert.Equal(t, []string{"a", "other"}, keysOf(added.to))
				assert.Equal(t, []string{"other", "a", "during", "during"}, pendingKeys(t, cl, "old"))
				assert.Equal(t, 2, old.run(t, cl).Deleted)

				require.NoError(t, cl.RecordChange(ChangeEvent{Key: "a", Operation: "delete"}))
				require.NoError(t, cl.SetPolicies([]string{"p", "old"}))
				assert.Equal(t, []string{"a"}, pendingKeys(t, cl, "p"), "p is not new any more")
			})
		}
	}
}

// Without a list the policies of the first call keep their events, so the guide names
// none first when a new policy is the only one.
func TestNewPolicyAfterEmptyList(t *testing.T) {
	cl, _ := openLogWith(t, strings.Replace(lineA, "put", "delete", 1)+"\n", 1<<20)
	require.NoError(t, cl.SetPolicies(nil))
	require.NoError(t, cl.SetPolicies([]string{"p"}))
	sync := newChangeLogSync()
	sync.to.data["a"] = []byte("not from the source")
	assert.Zero(t, sync.run(t, cl).Deleted)
	assert.Equal(t, []string{"a"}, keysOf(sync.to))
}

// When the events cannot be marked, or the list cannot be read, the policy is not named,
// and the next call takes it for a new one again.
func TestNewPolicyNotMarked(t *testing.T) {
	begin := func(t *testing.T) (*JSONLChangeLog, string) {
		cl, path := openLogWith(t, lineA+"\n", 1<<20)
		require.NoError(t, cl.SetPolicies([]string{"q"}))
		return cl, path
	}
	check := func(t *testing.T, cl *JSONLChangeLog, path string) {
		assertContent(t, path+".policy", `["q"]`+"\n")
		assert.Equal(t, []string{"a"}, pendingKeys(t, cl, "p"))
		recordKeys(t, cl, "b")
		require.NoError(t, cl.SetPolicies([]string{"q", "p"}))
		assert.Empty(t, pendingKeys(t, cl, "p"))
		assert.Equal(t, []string{"a", "b"}, pendingKeys(t, cl, "q"))
		assertNoTempFile(t, path)
	}
	t.Run("marks", func(t *testing.T) {
		cl, path := begin(t)
		setRename(t, func(_, _ string) error { return errors.New("disk is gone") })
		require.ErrorContains(t, cl.SetPolicies([]string{"q", "p"}), "disk is gone")
		setRename(t, os.Rename)
		check(t, cl, path)
	})
	t.Run("list", func(t *testing.T) {
		cl, path := begin(t)
		list := path + ".policy"
		require.NoError(t, os.Rename(list, list+".kept"))
		require.NoError(t, os.Mkdir(list, 0o700))
		require.ErrorContains(t, cl.SetPolicies([]string{"q", "p"}), "failed to read the policies")
		require.NoError(t, os.Remove(list))
		require.NoError(t, os.Rename(list+".kept", list))
		check(t, cl, path)
	})
}

// fullEvent records an event of exactly maxEventSize bytes.
func fullEvent(t *testing.T, cl *JSONLChangeLog, path string) {
	t.Helper()
	event := ChangeEvent{Key: "a", Operation: "put", Timestamp: time.Unix(1, 0).UTC(), ETag: "x"}
	require.NoError(t, cl.RecordChange(event))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.Truncate(path, 0))
	event.ETag = strings.Repeat("x", maxEventSize-int(info.Size())+2)
	require.NoError(t, cl.RecordChange(event))
	info, err = os.Stat(path)
	require.NoError(t, err)
	require.EqualValues(t, maxEventSize+1, info.Size())
}

// Policies whose marks do not fit into each event are refused before one of them
// gets an event that it could never acknowledge. JSON writes "<" as six bytes.
func TestPoliciesTooLong(t *testing.T) {
	half := strings.Repeat("h", maxAckSize/2)
	for name, policies := range map[string][]string{
		"one id":       {strings.Repeat("p", maxAckSize)},
		"escaped id":   {strings.Repeat("<", maxAckSize/6)},
		"ids together": {half, half[1:]},
	} {
		t.Run(name, func(t *testing.T) {
			cl, path := openLogWith(t, lineA+"\n", 1)
			require.ErrorIs(t, cl.SetPolicies(policies), errPoliciesTooLong)
			assert.NoFileExists(t, path+".policy")

			sync := newChangeLogSync()
			sync.store("a", "content")
			sync.policy.ID = policies[len(policies)-1]
			if len(policies) > 1 {
				require.NoError(t, cl.SetPolicies(policies[:1]))
			}
			_, err := sync.SyncIncremental(t.Context(), cl)
			require.ErrorIs(t, err, errPoliciesTooLong)
			assert.Empty(t, sync.to.data)

			// Nor does a sync start with a list that somebody has written.
			list, err := json.Marshal(policies)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path+".policy", list, 0o600))
			_, err = sync.SyncIncremental(t.Context(), cl)
			require.ErrorIs(t, err, errPoliciesTooLong)
			assertContent(t, path, lineA+"\n")
		})
	}
}

// Policies that just fit can all acknowledge the longest event, and the log is then
// rotated. Those that replace them begin after the event, although it has the marks of
// the earlier ones.
func TestPoliciesFillEvent(t *testing.T) {
	cl, path := openLogWith(t, "", 1)
	fullEvent(t, cl, path)
	ids := func(first, second string) []string {
		size := maxAckSize - len(`{"":true,"":true}`)
		return []string{strings.Repeat(first, size/2), strings.Repeat(second, size-size/2)}
	}
	retired, policies := ids("r", "s"), ids("p", "q")
	require.ErrorIs(t, cl.SetPolicies([]string{policies[0], policies[1] + "q"}), errPoliciesTooLong)
	require.NoError(t, cl.SetPolicies(retired))
	require.NoError(t, cl.MarkProcessed("a", retired[0]))
	assert.Empty(t, backupsOf(t, path))
	require.NoError(t, cl.SetPolicies(policies))
	assert.Empty(t, pendingKeys(t, cl, policies[0]))
	assert.Empty(t, pendingKeys(t, cl, policies[1]))
	assert.Equal(t, []string{"a"}, pendingKeys(t, cl, retired[0]), "its mark has made room")

	require.NoError(t, os.Truncate(path, 0))
	fullEvent(t, cl, path)
	require.NoError(t, cl.MarkProcessed("a", policies[0]))
	assert.Empty(t, backupsOf(t, path))
	require.NoError(t, cl.MarkProcessed("a", policies[1]))
	assert.Len(t, backupsOf(t, path), 1)
}

// A policy is registered only when its name in the list is durable. When the
// directory cannot be synced after the rename, each further try fails too, in
// this change log and in another one, until the sync works.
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

	require.ErrorIs(t, cl.SetPolicies([]string{"p"}), failed)
	require.ErrorIs(t, cl.SetPolicies([]string{"p"}), failed)
	for _, try := range []*JSONLChangeLog{cl, other} {
		_, err := try.pending(t.Context(), "p")
		require.ErrorIs(t, err, failed)
	}

	result, synced = nil, 0
	require.NoError(t, cl.SetPolicies([]string{"p"}))
	events, err := other.pending(t.Context(), "p")
	require.NoError(t, err)
	assert.Len(t, events, 1)
	assert.Equal(t, 2, synced)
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
			if synced == 1 { // for the file of the cut-off line, which is still in the log
				assertContent(t, path, content)
			}
			return nil
		})
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
		assert.Equal(t, 2, synced)
		assertContent(t, path+".partial", cutLine+"\n")

		setSyncDir(t, func(string) error { return nil })
		require.NoError(t, cl.MarkProcessed("a", "p"))
		assert.Equal(t, []string{"b"}, pendingKeys(t, cl, "p"))
		require.NoError(t, cl.SetPolicies([]string{"p"}))
		require.NoError(t, cl.Rotate())
		assert.Len(t, backupsOf(t, path), 1)
		assert.FileExists(t, path+".policy")
		assert.FileExists(t, path+".lock")
		files, err := os.ReadDir(linkDir)
		require.NoError(t, err)
		assert.Len(t, files, 1)
	})
}
