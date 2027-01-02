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

// segmentLine is a line for the key that the policies have processed.
func segmentLine(key, operation string, policies ...string) string {
	marks := make([]string, 0, len(policies))
	for _, policy := range policies {
		marks = append(marks, `"`+policy+`":true`)
	}
	return `{"key":"` + key + `","operation":"` + operation +
		`","timestamp":"2025-01-02T03:04:05Z","processed":{` + strings.Join(marks, ",") + "}}\n"
}

// logFiles returns the content of each segment and backup in the directory of the log
// and of the log itself, by name.
func logFiles(t *testing.T, path string) map[string]string {
	t.Helper()
	names, err := filepath.Glob(path + ".[s0-9]*")
	require.NoError(t, err)
	files := map[string]string{}
	for _, name := range append(names, path) {
		if strings.Contains(name, ".sync") {
			continue // the lock of a sync
		}
		content, err := os.ReadFile(name) // #nosec G304 -- in the directory of the test
		require.NoError(t, err)
		files[filepath.Base(name)] = string(content)
	}
	return files
}

// A segment that is missing between two others is damage. Each use of the log names the
// file, and nothing is applied, marked or moved. A change can still be recorded. When
// the file is back, the sync applies all changes in their order.
func TestMissingSegment(t *testing.T) {
	for name, use := range map[string]func(cl *JSONLChangeLog) error{
		"GetUnprocessed": func(cl *JSONLChangeLog) error {
			events, err := cl.GetUnprocessed("p")
			if len(events) > 0 {
				return errors.New("events were returned")
			}
			return err
		},
		"MarkProcessed": func(cl *JSONLChangeLog) error { return cl.MarkProcessed("a", "p") },
		"SetPolicies":   func(cl *JSONLChangeLog) error { return cl.SetPolicies([]string{"p", "new"}) },
		"Rotate":        func(cl *JSONLChangeLog) error { return cl.Rotate() },
	} {
		t.Run(name, func(t *testing.T) {
			inBothModes(t, func(t *testing.T, closeIdle bool) {
				path := filepath.Join(t.TempDir(), "changes.jsonl")
				cl := openChangeLog(t, path, closeIdle)
				require.NoError(t, cl.SetPolicies([]string{"p"}))
				require.NoError(t, os.WriteFile(path+".seg000004", []byte(segmentLine("a", "delete")), 0o600))
				require.NoError(t, os.WriteFile(path+".seg000006", []byte(segmentLine("b", "put")), 0o600))
				before := logFiles(t, path)

				err := use(cl)
				require.ErrorIs(t, err, errChangeLogDamaged)
				require.ErrorContains(t, err, path+".seg000005")
				assert.Equal(t, before, logFiles(t, path))

				sync := newChangeLogSync()
				sync.to.data["a"] = []byte("old")
				sync.store("a", "new")
				sync.store("b", "content")
				_, err = sync.SyncIncremental(t.Context(), cl)
				require.ErrorIs(t, err, errChangeLogDamaged)
				require.ErrorContains(t, err, path+".seg000005")
				assert.Equal(t, before, logFiles(t, path))
				assert.Equal(t, "old", string(sync.to.data["a"]))

				recordKeys(t, cl, "c")
				sync.store("c", "content")
				require.NoError(t, os.WriteFile(path+".seg000005", []byte(segmentLine("a", "put")), 0o600))
				result := sync.run(t, cl)
				assert.Equal(t, 1, result.Deleted)
				assert.Equal(t, 3, result.Synced)
				assert.Equal(t, "new", string(sync.to.data["a"]))
				assert.Empty(t, pendingOperations(t, cl))
			})
		})
	}
}

// SetPolicies moves no segment to a backup while one is missing, also when the policies
// have processed all that is left.
func TestMissingSegmentKeepsProcessedOnes(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		logged := captureLog(t)
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		cl := openChangeLog(t, path, closeIdle)
		require.NoError(t, os.WriteFile(path+".seg000001", []byte(segmentLine("a", "delete", "p")), 0o600))
		require.NoError(t, os.WriteFile(path+".seg000003", []byte(segmentLine("b", "put", "p")), 0o600))
		before := logFiles(t, path)

		require.NoError(t, cl.SetPolicies([]string{"p"}))
		assert.Equal(t, before, logFiles(t, path))
		assert.Contains(t, logged.String(), "changes.jsonl.seg000002")
	})
}

// Guard: a retirement that stops between two segments leaves a log that still opens. The
// oldest segments are gone and the others follow each other, whatever the first number is.
func TestStoppedRetirementLeavesNoGap(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		captureLog(t)
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		cl := openChangeLog(t, path, closeIdle)
		for _, name := range []string{".seg000001", ".seg000002", ".seg000003"} {
			require.NoError(t, os.WriteFile(path+name, []byte(segmentLine("a", "put", "p")), 0o600))
		}
		stopped := errors.New("stopped")
		setRename(t, func(from, to string) error {
			if strings.HasSuffix(from, ".seg000002") {
				return stopped
			}
			return os.Rename(from, to)
		})
		require.ErrorIs(t, cl.Rotate(), stopped)
		renameLog = os.Rename

		after := openChangeLog(t, path, closeIdle)
		segments, err := after.segments()
		require.NoError(t, err)
		assert.Equal(t, []int{2, 3}, segments)
		assert.Equal(t, []string{"a", "a"}, pendingKeys(t, after, "q"))
	})
}

// After a retirement whose sync of the directory failed, the next one syncs it before it
// moves a newer segment. Otherwise a power loss could bring back only the older one.
func TestRotateSyncsEarlierRetirement(t *testing.T) {
	inBothModes(t, func(t *testing.T, closeIdle bool) {
		path := filepath.Join(t.TempDir(), "changes.jsonl")
		cl := openChangeLog(t, path, closeIdle)
		for _, name := range []string{".seg000001", ".seg000002", ".seg000003"} {
			require.NoError(t, os.WriteFile(path+name, []byte(segmentLine("a", "put")), 0o600))
		}
		failed := errors.New("sync failed")
		setSyncDir(t, func(string) error {
			if _, err := os.Stat(path + ".seg000001"); err == nil {
				return nil // before the first move
			}
			return failed
		})
		require.ErrorIs(t, cl.Rotate(), failed)
		require.NoFileExists(t, path+".seg000001")
		require.FileExists(t, path+".seg000002")

		require.ErrorIs(t, cl.Rotate(), failed)
		assert.FileExists(t, path+".seg000002")

		syncDir = func(string) error { return nil }
		require.NoError(t, cl.Rotate())
		assert.NoFileExists(t, path+".seg000002")
		assert.NoFileExists(t, path+".seg000003")
	})
}
