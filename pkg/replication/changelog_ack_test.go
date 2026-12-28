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
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two ways to mark the events of the key b for the policy p.
var markCalls = map[string]func(t *testing.T, cl *JSONLChangeLog) error{
	"MarkProcessed": func(_ *testing.T, cl *JSONLChangeLog) error { return cl.MarkProcessed("b", "p") },
	"acknowledge": func(t *testing.T, cl *JSONLChangeLog) error {
		return cl.acknowledge(pendingOf(t, cl, "b"), "p")
	},
}

// markedB is lineB after the policy p has processed it.
var markedB = strings.Replace(lineB, "{}", `{"p":true}`, 1)

// pendingOf returns the last event of the key that the policy p has not processed.
// It reads only the policy's events, so it keeps little of a log whose other
// events are processed.
func pendingOf(t *testing.T, cl *JSONLChangeLog, key string) pendingEvent {
	t.Helper()
	events, err := cl.pending("p")
	require.NoError(t, err)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Key == key {
			return events[i]
		}
	}
	require.Fail(t, "no pending event", "key %s", key)
	return pendingEvent{}
}

// assertNoTempFile checks that no temporary file is left beside the log.
func assertNoTempFile(t *testing.T, path string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".changelog-tmp-*"))
	require.NoError(t, err)
	assert.Empty(t, left)
}

// Marking an event copies the log one line at a time, so it allocates much less
// than the size of the log. The lines are long because of a field that this
// version does not know and so does not decode.
func TestMarkMemory(t *testing.T) {
	const lineSize, lines = 256 << 10, 64
	long := strings.Replace(strings.TrimSuffix(lineA, "}"), "{}", `{"p":true}`, 1) +
		`,"later":"` + strings.Repeat("x", lineSize) + `"}` + "\n"
	for name, mark := range markCalls {
		t.Run(name, func(t *testing.T) {
			content := strings.Repeat(long, lines)
			cl, path := openLogWith(t, content+lineB+"\n", 1<<30)
			allocated := allocatedBy(func() { require.NoError(t, mark(t, cl)) })
			assert.Less(t, allocated, uint64(lines*lineSize/2))

			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.True(t, content+markedB+"\n" == string(got), "only the event of the key b has changed")
			assertNoTempFile(t, path)
		})
	}
}

// Marking an event keeps no other event in memory. The new log replaces the old
// one when the whole log is read, so the objects that are alive then are what is
// kept.
func TestMarkKeepsNoEvent(t *testing.T) {
	const events = 20000
	processed := strings.Replace(lineA, "{}", `{"p":true}`, 1) + "\n"
	for name, mark := range markCalls {
		t.Run(name, func(t *testing.T) {
			var objects uint64
			setRename(t, func(oldPath, newPath string) error {
				var stats runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&stats)
				objects = stats.HeapObjects
				return os.Rename(oldPath, newPath)
			})
			kept := func(lines int) uint64 {
				cl, _ := openLogWith(t, strings.Repeat(processed, lines)+lineB+"\n", 1<<30)
				require.NoError(t, mark(t, cl))
				return objects
			}
			few := kept(1)
			assert.Less(t, kept(events), few+events/2)
		})
	}
}

// An event that has left the log cannot be marked. The error says so, and the
// log that has taken the place of the old one stays as it is.
func TestAcknowledgeRotatedEvent(t *testing.T) {
	withID := func(id string) string { return strings.TrimSuffix(lineB, "}") + `,"id":"` + id + `"}` + "\n" }
	for name, now := range map[string]string{
		"empty log":                "",
		"fewer events":             lineB + "\n",
		"another key":              lineB + "\n" + lineA + "\n",
		"another id":               lineB + "\n" + withID("new"),
		"no id":                    lineB + "\n" + lineB + "\n",
		"only the cut-off line":    cutLine,
		"cut-off line in its line": lineB + "\n" + cutLine,
	} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			// The maximum size is reached, so a marked log would be rotated.
			cl, path := openLogWith(t, lineA+"\n"+withID("old"), 1)
			event := pendingOf(t, cl, "b")
			require.NoError(t, cl.Rotate())
			require.NoError(t, os.WriteFile(path, []byte(now), 0o600))

			require.ErrorIs(t, cl.acknowledge(event, "p"), errChangeEventRotated)
			assertContent(t, path, now)
			assert.Len(t, backupsOf(t, path), 1)
			assertNoTempFile(t, path)
		})
	}
}

// An error leaves the log as it was, also when the event was found before it, and
// no temporary file stays behind.
func TestAcknowledgeFailureKeepsLog(t *testing.T) {
	failed := errors.New("rename failed")
	tooLong := strings.TrimSuffix(lineB, "}") + `,"later":"` + strings.Repeat("x", maxLineSize-len(lineB)-len(`,"later":""`)) + `"}`
	require.Len(t, tooLong, maxLineSize)
	for name, test := range map[string]struct {
		content string
		rename  func(string, string) error
		want    error
	}{
		"damaged line after the event": {lineB + "\n" + lineA + "\n" + cutLine + "\n" + lineA + "\n", os.Rename, errChangeLogDamaged},
		"no room for the mark":         {tooLong + "\n" + lineA + "\n", os.Rename, errChangeEventTooLong},
		"rename fails":                 {lineB + "\n" + lineA + "\n", func(string, string) error { return failed }, failed},
	} {
		t.Run(name, func(t *testing.T) {
			cl, path := openLogWith(t, lineB+"\n", 1<<30)
			event := pendingOf(t, cl, "b")
			require.NoError(t, os.WriteFile(path, []byte(test.content), 0o600))
			setRename(t, test.rename)

			require.ErrorIs(t, cl.acknowledge(event, "p"), test.want)
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.True(t, test.content == string(got), "the log has not changed")
			assertNoTempFile(t, path)
		})
	}
}

// The rewrite keeps a cut-off last line, and the log is not rotated with it.
func TestAcknowledgeKeepsCutLastLine(t *testing.T) {
	captureLog(t)
	cl, path := openLogWith(t, lineB+"\n"+cutLine, 1)
	require.NoError(t, cl.acknowledge(pendingOf(t, cl, "b"), "p"))
	assertContent(t, path, markedB+"\n"+cutLine)
	assert.Empty(t, backupsOf(t, path))
	assertNoTempFile(t, path)
}

// A full log is rotated only when each policy that reads it has processed every
// event, wherever in the log the pending one is.
func TestAcknowledgeRotatesProcessedLog(t *testing.T) {
	doneA := strings.Replace(lineA, "{}", `{"p":true,"q":true}`, 1) + "\n"
	waitingA := strings.Replace(lineA, "{}", `{"p":true,"q":false}`, 1) + "\n"
	doneB := strings.Replace(lineB, "{}", `{"q":true}`, 1) + "\n"
	for name, test := range map[string]struct {
		content string
		backups int
	}{
		"all processed":        {doneA + doneB + doneA, 1},
		"first event pending":  {waitingA + doneB + doneA, 0},
		"marked event pending": {doneA + lineB + "\n" + doneA, 0},
		"last event pending":   {doneA + doneB + waitingA, 0},
	} {
		t.Run(name, func(t *testing.T) {
			cl, path := openLogWith(t, "", 1)
			for _, policyID := range []string{"p", "q"} {
				_, err := cl.GetUnprocessed(policyID)
				require.NoError(t, err)
			}
			require.NoError(t, os.WriteFile(path, []byte(test.content), 0o600))
			require.NoError(t, cl.acknowledge(pendingOf(t, cl, "b"), "p"))
			assert.Len(t, backupsOf(t, path), test.backups)
		})
	}
}
